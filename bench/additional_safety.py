"""Sampled admission/runtime guard for additional.sh, not a sandbox or quota."""

import datetime
import json
import math
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time

GIB = 1024 ** 3


class SafetyAbort(BaseException):
    """Deliberately bypass per-tool/per-target Exception handlers."""

    def __init__(self, reason, sample=None):
        super().__init__(reason)
        self.reason = reason
        self.sample = sample


def settings_from_env(environment):
    def number(name, default, minimum, maximum=None, integer=False):
        raw = environment.get(name, str(default))
        try:
            value = int(raw) if integer else float(raw)
        except (TypeError, ValueError):
            raise ValueError(name + ' must be a finite number') from None
        if not math.isfinite(value) or value < minimum or (maximum is not None and value > maximum):
            raise ValueError(name + ' is outside the permitted safety range')
        return value

    cpus = os.cpu_count()
    if not cpus or cpus < 1:
        raise SafetyAbort('sensor_failure: logical CPU count unavailable')
    return {
        'workers': number('WORKERS', 1, 1, 2, integer=True),
        'gomaxprocs': number('GOMAXPROCS', 2, 1, 2, integer=True),
        'min_free_bytes': math.ceil(number('BENCH_MIN_FREE_GIB', 8, 8) * GIB),
        'max_runtime_bytes': (math.floor(number('BENCH_MAX_RUNTIME_GIB', 3, 0.000001) * GIB)
                              if 'BENCH_MAX_RUNTIME_GIB' in environment else None),
        'runtime_margin_bytes': GIB // 2,
        'max_load1': number('BENCH_MAX_LOAD1', cpus, 0.000001, cpus),
        'linux_min_available_fraction': number('BENCH_MIN_MEM_AVAILABLE_FRACTION', 0.2, 0.2, 1),
        'logical_cpus': cpus, 'mac_pressure_level': 1,
        'sample_interval_seconds': 1, 'size_interval_seconds': 5, 'nice_increment': 10,
        'go_flags_appended': '-count=1 -p=1',
        'limitation': 'Sampled guard only; not a sandbox, hard storage quota, or resource guarantee.',
    }


class Sensors:
    def sample(self, paths):
        sample = {'unix': time.time(), 'monotonic': time.monotonic(),
                  'load1': os.getloadavg()[0],
                  'free_bytes': {str(path): shutil.disk_usage(path).free for path in paths}}
        if sys.platform == 'darwin':
            result = subprocess.run(['sysctl', '-n', 'kern.memorystatus_vm_pressure_level'],
                                    capture_output=True, text=True, timeout=1)
            if result.returncode:
                raise RuntimeError('memory pressure sysctl failed: ' + result.stderr.strip())
            sample['mac_pressure_level'] = int(result.stdout.strip())
        elif sys.platform.startswith('linux'):
            values = {}
            with open('/proc/meminfo') as stream:
                for line in stream:
                    key, value = line.split(':', 1)
                    if key in ('MemTotal', 'MemAvailable'):
                        fields = value.split()
                        if len(fields) != 2 or fields[1] != 'kB':
                            raise RuntimeError('unexpected /proc/meminfo units')
                        values[key] = int(fields[0]) * 1024
            sample['linux_mem_total_bytes'] = values['MemTotal']
            sample['linux_mem_available_bytes'] = values['MemAvailable']
        else:
            raise RuntimeError('unsupported memory-pressure sensor platform: ' + sys.platform)
        return sample

    def runtime_bytes(self, runtime):
        total = 0
        if not runtime.is_dir() or runtime.is_symlink():
            raise RuntimeError('runtime directory missing or replaced')
        def walk_error(error):
            if (isinstance(error, FileNotFoundError) and error.filename
                    and Path(error.filename).is_relative_to(runtime) and Path(error.filename) != runtime):
                return  # A build can remove a temporary subtree while it is being scanned.
            raise error
        for base, dirs, files in os.walk(runtime, followlinks=False, onerror=walk_error):
            for name in files + dirs:
                try:
                    entry = (Path(base) / name).lstat()
                except FileNotFoundError:
                    # Go may remove a temporary file between readdir and lstat.
                    continue
                if not stat.S_ISDIR(entry.st_mode):
                    total += entry.st_size
        return total


def process_table():
    # Birth identity and group membership only; never collect secret argv/env.
    try:
        result = subprocess.run(['ps', '-axo', 'pid=,ppid=,pgid=,stat=,lstart='],
                                capture_output=True, text=True, timeout=2,
                                env={**os.environ, 'LC_ALL': 'C'})
    except (OSError, subprocess.SubprocessError) as error:
        raise RuntimeError('process identity sensor failed: ' + str(error)) from error
    if result.returncode:
        raise RuntimeError('cannot inventory process identities: ' + result.stderr.strip())
    table = {}
    for line in result.stdout.splitlines():
        parts = line.split(None, 4)
        if len(parts) == 5:
            table[int(parts[0])] = (int(parts[1]), int(parts[2]), parts[4], parts[3])
    if os.getpid() not in table:
        raise RuntimeError('incomplete process identity inventory')
    return table


class OwnedProcess:
    def __init__(self, process):
        self.process = process
        self.identities = {}
        self.groups_signaled = []
        self.remaining = []
        self.proven_gone = False
        self.errors = []

    def observe(self):
        table = process_table()
        if not self.identities:
            row = table.get(self.process.pid)
            if row is None or row[1] != self.process.pid:
                raise RuntimeError('cannot establish invocation child birth identity')
            self.identities[self.process.pid] = row[2]
        # A live birth-identified member anchors each still-owned process group.
        groups = {row[1] for pid, row in table.items() if self.identities.get(pid) == row[2]}
        changed = True
        while changed:
            changed = False
            for pid, row in table.items():
                ppid, pgid, birth = row[:3]
                parent = table.get(ppid)
                if pid not in self.identities and (pgid in groups or (
                        parent is not None and self.identities.get(ppid) == parent[2])):
                    self.identities[pid] = birth
                    groups.add(pgid)
                    changed = True
        self.remaining = [pid for pid, row in table.items() if self.identities.get(pid) == row[2]]
        return table

    def exited(self):
        # Do not reap the leader until group cleanup: even its zombie retains
        # the captured birth identity, so an orphan group never needs guessing.
        if self.process.returncode is not None:
            return True
        if hasattr(os, 'waitid') and hasattr(os, 'WNOWAIT'):
            result = os.waitid(os.P_PID, self.process.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            return result is not None
        row = self.observe().get(self.process.pid)
        if row is None:
            raise RuntimeError('unreaped owned leader disappeared')
        return row[3].startswith('Z')

    def signal(self, table, number):
        groups = {row[1] for pid, row in table.items()
                  if self.identities.get(pid) == row[2] and row[1] != os.getpgrp()}
        for group in groups:
            try:
                os.killpg(group, number)
                self.groups_signaled.append(group)
            except ProcessLookupError:
                pass

    def stop(self):
        if self.proven_gone:
            return
        # Always finish process control before any evidence callback can run.
        for number, seconds in ((signal.SIGTERM, 2), (signal.SIGKILL, 3)):
            try:
                # Keep the unreaped leader as the original group's identity.
                table = self.observe()
                if self.exited() and not [pid for pid in self.remaining if pid != self.process.pid]:
                    self.process.wait(timeout=1)
                    self.observe()
                    if not self.remaining:
                        self.proven_gone = True
                        return
                self.signal(table, number)
                deadline = time.monotonic() + seconds
                while time.monotonic() < deadline:
                    self.observe()
                    if self.exited() and not [pid for pid in self.remaining if pid != self.process.pid]:
                        self.process.wait(timeout=1)
                        self.observe()
                    if not self.remaining:
                        self.proven_gone = True
                        return
                    time.sleep(0.05)
            except (OSError, RuntimeError, subprocess.SubprocessError) as error:
                self.errors.append(str(error))
                # Retry fresh identities, never signal a stale inventory.
        try:
            self.observe()
            self.proven_gone = not self.remaining
        except (OSError, RuntimeError, subprocess.SubprocessError) as error:
            self.errors.append(str(error))


# Gate the exec until the parent has inventoried the sleeping leader's birth.
# This closes the fast-parent-exit race without trusting a recycled PGID.
_LAUNCH = ('import os,sys; fd=int(sys.argv[1]); token=os.read(fd,1); os.close(fd); '
           'os.nice(10) if token == b"x" else sys.exit(125); '
           'os.execvpe(sys.argv[2],sys.argv[2:],os.environ)')


def _cores(value):
    # Accept only finite, nonnegative numbers; bool is rejected even though it subclasses int.
    return (isinstance(value, (int, float)) and not isinstance(value, bool)
            and math.isfinite(value) and value >= 0)


class Guard:
    def __init__(self, result, source, settings, sensors=None, *, runtime_parent=None):
        self.result = Path(result).resolve()
        self.source = Path(source).resolve()
        self.settings = settings.copy()
        self.sensors = sensors or Sensors()
        # Production deliberately ignores TMPDIR/tempfile.gettempdir(): a temp
        # fixture beneath the checkout would silently inherit its Go module.
        # runtime_parent is an explicit unit-test seam, not an environment knob.
        self.runtime_parent = Path('/tmp' if runtime_parent is None else runtime_parent).resolve(strict=True)
        self._check_module_ancestors(self.runtime_parent)
        self.runtime_parent_identity = self._identity(self.runtime_parent)
        self.parent_identity = self._identity(self.result)
        self.runtime = Path(tempfile.mkdtemp(prefix='gokaiju-additional-', dir=self.runtime_parent))
        self.identity = self._identity(self.runtime)
        self.runtime_name = self.runtime.name
        (self.runtime / 'gocache').mkdir()
        (self.runtime / 'tmp').mkdir()
        self.samples = []
        self.failure = None
        self.last_size_at = None
        self.last_size = None
        self.owners = []
        self.evidence_errors = []
        self.cleanup = None
        self.last_command = None
        self.runtime_environment = {}

    @staticmethod
    def _identity(path):
        entry = path.lstat()
        if not stat.S_ISDIR(entry.st_mode) or path.is_symlink():
            raise RuntimeError('refusing non-directory/symlink runtime ancestor: ' + str(path))
        return entry.st_dev, entry.st_ino

    @staticmethod
    def _check_module_ancestors(directory):
        for ancestor in (directory, *directory.parents):
            for name in ('go.mod', 'go.work'):
                candidate = ancestor / name
                try:
                    candidate.lstat()
                except FileNotFoundError:
                    continue
                raise SafetyAbort('runtime parent is inside a Go module/workspace: ' + str(candidate))

    def _check_runtime_identity(self):
        if (self._identity(self.result) != self.parent_identity or
                self._identity(self.runtime_parent) != self.runtime_parent_identity or
                self.runtime_parent.resolve() != self.runtime_parent or
                self._identity(self.runtime) != self.identity or self.runtime.resolve() != self.runtime or
                self.runtime.parent != self.runtime_parent or self.runtime.name != self.runtime_name):
            raise RuntimeError('runtime identity/symlink/path changed')

    def environment(self, inherited):
        result = dict(inherited)
        result.update({'GOCACHE': str(self.runtime / 'gocache'), 'TMPDIR': str(self.runtime / 'tmp'),
                       'GOTMPDIR': str(self.runtime / 'tmp'),
                       'GOMAXPROCS': str(self.settings['gomaxprocs'])})
        self.runtime_environment = {key: result[key] for key in
                                    ('GOCACHE', 'TMPDIR', 'GOTMPDIR', 'GOMAXPROCS', 'GOTOOLCHAIN',
                                     'GOFLAGS', 'GOMODCACHE') if key in result}
        return result

    def abort(self, reason, sample=None):
        if self.failure is None:
            self.failure = SafetyAbort(reason, sample)
        raise self.failure

    def check(self, force_size=False):
        if self.failure is not None:
            raise self.failure
        sample = {'unix': time.time(), 'monotonic': time.monotonic()}
        try:
            self._check_runtime_identity()
            self._check_module_ancestors(self.runtime_parent)
            sample.update(self.sensors.sample((self.source, self.result, self.runtime)))
            load = sample['load1']
            if not math.isfinite(load) or load < 0:
                raise RuntimeError('invalid load sensor value')
            free = sample['free_bytes']
            if any(not isinstance(free[str(path)], int) or free[str(path)] < 0
                   for path in (self.source, self.result, self.runtime)):
                raise RuntimeError('invalid filesystem free-space sensor value')
            if 'mac_pressure_level' in sample:
                if sample['mac_pressure_level'] != self.settings['mac_pressure_level']:
                    self.abort('memory_pressure', sample)
            elif 'linux_mem_total_bytes' in sample:
                total, available = sample['linux_mem_total_bytes'], sample['linux_mem_available_bytes']
                if total <= 0 or available < 0 or available > total:
                    raise RuntimeError('invalid Linux memory sensor values')
                if available / total < self.settings['linux_min_available_fraction']:
                    self.abort('memory_pressure', sample)
            else:
                raise RuntimeError('memory pressure sensor missing')
            if min(free.values()) < self.settings['min_free_bytes']:
                self.abort('free_disk_below_minimum', sample)
            if self.last_size_at is None:
                start = self.settings['runtime_start_free_bytes'] = free[str(self.runtime)]
                budget = start - self.settings['min_free_bytes'] - self.settings['runtime_margin_bytes']
                cap = self.settings['max_runtime_bytes']
                self.settings['max_runtime_bytes'] = budget if cap is None else min(budget, cap)
                if budget <= 0:
                    self.abort('no_runtime_budget', sample)
            if 'max_external_cpu_cores' in self.settings:
                # Pair mode: rejection uses the tool's external CPU attribution only, never host load1.
                external = sample.get('external_cpu_cores')
                if not _cores(external):
                    raise RuntimeError('invalid external CPU sensor value')
                if external > self.settings['max_external_cpu_cores']:
                    self.abort('external_cpu_above_maximum', sample)
            elif load > self.settings['max_load1']:
                self.abort('load_above_maximum', sample)
            now = time.monotonic()
            if force_size or self.last_size_at is None or now - self.last_size_at >= self.settings['size_interval_seconds']:
                self.last_size = self.sensors.runtime_bytes(self.runtime)
                if not isinstance(self.last_size, int) or self.last_size < 0:
                    raise RuntimeError('invalid runtime size sensor value')
                self.last_size_at = now
            sample['runtime_bytes'] = self.last_size
            sample['runtime_size_sample_monotonic'] = self.last_size_at
            if self.last_size > self.settings['max_runtime_bytes']:
                self.abort('runtime_size_above_maximum', sample)
        except SafetyAbort as error:
            self.abort(error.reason, sample)
        except (OSError, RuntimeError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
            sample['sensor_error'] = str(error)
            self.abort('sensor_failure: ' + str(error), sample)
        finally:
            self.samples.append(sample)
        return sample

    def evidence(self, path, value, writer=None):
        try:
            if writer is not None:
                writer(Path(path), value)
            else:
                Path(path).parent.mkdir(parents=True, exist_ok=True)
                Path(path).write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')
            return True
        except Exception as error:
            self.evidence_errors.append({'path': str(path), 'error': str(error)})
            print('additional evidence write failed: ' + str(path) + ': ' + str(error), file=sys.stderr)
            return False

    def run(self, command, cwd, environment, logfile, timeout, interrupted=lambda: 0):
        start_wall, start_mono = time.time(), time.monotonic_ns()
        offset = start_wall - time.monotonic()
        max_gap = 0.0
        first_sample = len(self.samples)
        process = owner = None
        reason = error_text = None
        raw_exit = None
        pending = None
        read_fd = write_fd = None
        try:
            self.check(force_size=True)  # Admission: no child exists on refusal.
            read_fd, write_fd = os.pipe()
            process = subprocess.Popen([sys.executable, '-c', _LAUNCH, str(read_fd), *command],
                                       cwd=cwd, env=environment, stdout=logfile,
                                       stderr=subprocess.STDOUT, start_new_session=True,
                                       pass_fds=(read_fd,))
            os.close(read_fd)
            read_fd = None
            owner = OwnedProcess(process)
            self.owners.append(owner)
            owner.observe()
            os.write(write_fd, b'x')
            os.close(write_fd)
            write_fd = None
            next_sample = time.monotonic() + self.settings['sample_interval_seconds']
            while not owner.exited():
                if interrupted():
                    reason = 'interrupted'
                    break
                if (time.monotonic_ns() - start_mono) / 1e9 >= timeout:
                    reason = 'outer_timeout'
                    break
                if time.monotonic() >= next_sample:
                    owner.observe()
                    self.check()
                    max_gap = max(max_gap, abs(time.time() - time.monotonic() - offset))
                    next_sample = time.monotonic() + self.settings['sample_interval_seconds']
                time.sleep(0.05)
            owner.observe()
            if any(pid != process.pid for pid in owner.remaining) and reason is None:
                reason = 'leftover_child_processes'
            if reason is None:
                self.check(force_size=True)
        except SafetyAbort as error:
            reason, pending = error.reason, error
        except (RuntimeError, subprocess.SubprocessError) as error:
            reason, error_text = 'sensor_failure: ' + str(error), str(error)
            if self.failure is None:
                self.failure = SafetyAbort(reason)
            pending = self.failure
        except BaseException as error:
            reason, error_text, pending = 'runner_error', str(error), error
        finally:
            if write_fd is not None:
                os.close(write_fd)
            if read_fd is not None:
                os.close(read_fd)
            if owner is not None:
                owner.stop()
                raw_exit = process.returncode
                if not owner.proven_gone:
                    reason = reason or 'owned_process_cleanup_incomplete'
                    if self.failure is None:
                        self.failure = SafetyAbort('owned_process_cleanup_incomplete')
                    pending = self.failure
            end_mono, end_wall = time.monotonic_ns(), time.time()
            elapsed = (end_mono - start_mono) / 1e9
            max_gap = max(max_gap, abs((end_wall - start_wall) - elapsed))
            code = (124 if reason == 'outer_timeout' else 128 + interrupted() if reason == 'interrupted' else
                    125 if reason else raw_exit if raw_exit is not None and raw_exit >= 0 else
                    128 - raw_exit if raw_exit is not None else 125)
            window = self.samples[first_sample:]
            loads = [s['load1'] for s in window if 'load1' in s]
            if 'max_external_cpu_cores' in self.settings:
                # Pair mode: host load1 stays a recorded diagnostic and never decides speed validity.
                externals = [s['external_cpu_cores'] for s in window if _cores(s.get('external_cpu_cores'))]
                peak = max(externals) if externals else None
                limit = self.settings['max_external_cpu_cores']
                high_load = bool(externals and peak > limit)
                load_ok = bool(externals and peak <= limit)
                mode = {'peak_external_cpu_cores': peak, 'max_external_cpu_cores': limit}
            else:
                high_load = bool(loads and max(loads) > self.settings['logical_cpus'] / 2)
                load_ok = bool(loads and max(loads) <= self.settings['logical_cpus'] / 2)
                mode = {}
            self.last_command = {
                'started_unix': start_wall, 'started_monotonic_ns': start_mono,
                'started_utc': datetime.datetime.fromtimestamp(start_wall, datetime.timezone.utc).isoformat(),
                'finished_unix': end_wall, 'finished_monotonic_ns': end_mono,
                'finished_utc': datetime.datetime.fromtimestamp(end_wall, datetime.timezone.utc).isoformat(),
                'seconds': elapsed, 'wall_seconds': end_wall - start_wall, 'exit': code,
                'process_exit': raw_exit, 'abort_reason': reason, 'runner_error': error_text,
                'cleanup_process_groups': sorted(set(owner.groups_signaled)) if owner else [],
                'observed_owned_processes': len(owner.identities) if owner else 0,
                'remaining_owned_processes': owner.remaining if owner else [],
                'descendants_proven_gone': owner.proven_gone if owner else process is None,
                'process_cleanup_errors': owner.errors if owner else [],
                'safety_samples': self.samples[first_sample:],
                'conditions': {'load1_start': loads[0] if loads else None,
                               'load1_max': max(loads) if loads else None,
                               'load1_end': loads[-1] if loads else None,
                               'high_load': high_load,
                               **mode,
                               'wall_monotonic_gap_seconds': max_gap,
                               'clock_or_sleep_discontinuity': max_gap > 1,
                               'speed_claims_valid': not reason and code == 0 and load_ok and max_gap <= 1},
            }
        if pending is not None:
            raise pending
        if interrupted():
            raise InterruptedError('interrupted; owned children terminated, evidence retained')
        return self.last_command

    def close(self):
        for owner in self.owners:
            owner.stop()
        outcome = {'path': str(self.runtime), 'identity': list(self.identity),
                   'parent': str(self.runtime_parent), 'parent_identity': list(self.runtime_parent_identity),
                   'bytes_before': None,
                   'bytes_removed': 0, 'removed': False, 'remaining_owned_processes': [],
                   'descendants_proven_gone': all(owner.proven_gone for owner in self.owners)}
        outcome['remaining_owned_processes'] = sorted({pid for owner in self.owners for pid in owner.remaining})
        try:
            if not outcome['descendants_proven_gone']:
                raise RuntimeError('runtime retained: owned descendants not proven gone')
            self._check_runtime_identity()
            if not shutil.rmtree.avoids_symlink_attacks:
                raise RuntimeError('runtime retained: symlink-safe rmtree unavailable')
            outcome['bytes_before'] = Sensors().runtime_bytes(self.runtime)
            shutil.rmtree(self.runtime)
            outcome['removed'] = True
            outcome['bytes_removed'] = outcome['bytes_before']
        except (OSError, RuntimeError) as error:
            outcome['error'] = str(error)
        self.cleanup = outcome
        evidence = {'settings': self.settings, 'failure': self.failure.reason if self.failure else None,
                    'failure_sample': self.failure.sample if self.failure else None,
                    'samples': self.samples, 'runtime_cleanup': outcome,
                    'runtime_environment': self.runtime_environment, 'last_command': self.last_command,
                    'evidence_errors': list(self.evidence_errors)}
        if not self.evidence(self.result / 'safety.json', evidence):
            print('additional safety evidence: ' + json.dumps(evidence, sort_keys=True), file=sys.stderr)
        return outcome


def restore_source(directory, baseline, expected, manifest, evidence):
    """Repair owned source before surfacing logging failures (including ENOSPC)."""
    directory, baseline = Path(directory), Path(baseline)
    errors = []

    def record(name, value):
        try:
            evidence(name, value)
        except Exception as error:
            errors.append(str(error))

    actual = manifest(directory)
    changed = [name for name in expected if name in actual and expected[name] != actual[name]]
    added = sorted(set(actual) - set(expected))
    deleted = sorted(set(expected) - set(actual))
    record('leftovers', {'changed': changed, 'added': added, 'deleted': deleted,
                         'before': actual, 'expected': expected})
    for name in sorted(added, key=lambda value: len(Path(value).parts), reverse=True):
        path = directory / name
        if path.is_dir() and not path.is_symlink():
            shutil.rmtree(path)
        elif path.exists() or path.is_symlink():
            path.unlink()
    for name in changed + deleted:
        source, dest = baseline / name, directory / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        if dest.exists() or dest.is_symlink():
            if dest.is_dir() and not dest.is_symlink():
                shutil.rmtree(dest)
            else:
                dest.unlink()
        if source.is_symlink():
            dest.symlink_to(os.readlink(source))
        else:
            shutil.copy2(source, dest)
            os.utime(dest, None)
    baseline_dirs = {str(path.relative_to(baseline)) for path in baseline.rglob('*') if path.is_dir()}
    for base, dirs, files in os.walk(directory, topdown=False, followlinks=False):
        path = Path(base)
        relative = path.relative_to(directory)
        if relative.parts and relative.parts[0] != '.git' and str(relative) not in baseline_dirs:
            try:
                path.rmdir()
            except OSError:
                pass
    restored = manifest(directory)
    record('restored', {'equal': restored == expected, 'manifest': restored})
    if restored != expected:
        raise RuntimeError('source restoration failed: ' + str(directory))
    return errors
