"""Cache-on/cache-off pair benchmark for gokaiju and gomutants (issue #2).

Usage: python3 bench/cache_pair.py PINNED_CLONE NEW_OUTPUT_DIR (both absolute).

The pinned commit is extracted with `git archive` into a single source tree under
the guard runtime (outside the evidence directory). The nochange scenario runs
first; the edit is then applied IN PLACE to that same tree, so both scenarios use
the same physical path (cache namespaces and build keys include it). The input
clone is only read. Every child runs under the sampled guard from
additional_safety.py. Timings come from a tiny wrapper (`--wrap`) that brackets
only the native command. Any safety, identity, sleep, or exit problem stops the
run; nothing is retried.
"""

import datetime
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tarfile
import time

ROOT = Path(__file__).resolve().parent.parent
SELF = Path(__file__).resolve()
sys.path.insert(0, str(ROOT / 'bench'))
from additional_safety import GIB, Guard, SafetyAbort, settings_from_env  # noqa: E402
from cache_pair_process import ProcessSensors  # noqa: E402

PIN = '5e8d6967632ac525710fe8003a87ca2614bca61e'
PKGS = ['./r1', './s1']
EDIT_FILE = 's1/angle.go'
EDIT_FROM = 'if val < 0 {'
EDIT_TO = 'if 0 > val {'
MUTATORS = 'ARITHMETIC_BASE,CONDITIONALS_BOUNDARY,CONDITIONALS_NEGATION,INCREMENT_DECREMENT,INVERT_NEGATIVES'
TOOLCHAIN = 'go1.25.7'
GOFLAGS = '-count=1 -p=1'
TOOLS = ['gokaiju', 'gomutants']
TRIALS = 3
TIMEOUT = 1800
GOKAIJU_BIN = ROOT / 'bench/work/bin/gokaiju'
GOMUTANTS_BIN = ROOT / 'bench/work/bin/gomutants'
GOMUTANTS_MODULE = 'github.com/gomutants/gomutants'
GOMUTANTS_VERSION = 'v0.7.3'
FLOOR_FREE_BYTES = 12 * GIB
CEILING_RUNTIME_BYTES = 3 * GIB
CEILING_LOAD = 4.0
PROCESS_TRACE = 'process-load.jsonl.gz'
PROCESS_ATTRIBUTION = {
    'source': ('/bin/ps -Aww table at every guard sample (admission, periodic, and the sample '
               'that trips a threshold), flushed before the threshold check'),
    'limits': ('generic attribution only: processes that start and exit between samples are not '
               'captured; ppid and pgid are as of each sample; a process reparented away from the '
               'runner is no longer attributed; no argv, environment, or paths are recorded; '
               'not a sandbox or complete accounting'),
    'cpu_units': ('ps_cpu_pct is ps %CPU per core (100 is one full core; multi-threaded processes '
                  'can exceed 100); cpu_seconds is cumulative CPU time from ps time=; load1 is the '
                  'system load average, not per process'),
}

INTERRUPTED = [0]
INVOCATIONS = []
SEEDS = {}
COUNTER = [0]


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, 'rb') as stream:
        for block in iter(lambda: stream.read(1 << 20), b''):
            digest.update(block)
    return digest.hexdigest()


def manifest(root):
    entries = {}
    for base, dirs, files in os.walk(root, followlinks=False):
        for name in dirs + files:
            path = Path(base) / name
            rel = path.relative_to(root).as_posix()
            if path.is_symlink():
                entries[rel] = ['link', os.readlink(path)]
            elif path.is_file():
                entries[rel] = ['file', sha256_file(path)]
    return entries


def manifest_digest(entries):
    return hashlib.sha256(json.dumps(entries, sort_keys=True).encode()).hexdigest()


def git_state(clone):
    head = subprocess.run(['git', '-C', str(clone), 'rev-parse', 'HEAD'],
                          capture_output=True, text=True, check=True).stdout.strip()
    # --no-optional-locks: status must not refresh the input clone's index.
    dirty = subprocess.run(['git', '--no-optional-locks', '-C', str(clone), 'status', '--porcelain'],
                           capture_output=True, text=True, check=True).stdout
    return head, dirty


def extract(archive, dest):
    if hasattr(tarfile, 'data_filter'):
        archive.extractall(dest, filter='data')
    else:
        archive.extractall(dest)


def materialize(clone, dest):
    data = subprocess.run(['git', '-C', str(clone), 'archive', '--format=tar', PIN],
                          capture_output=True, check=True).stdout
    dest.mkdir(parents=True)
    with tarfile.open(fileobj=io.BytesIO(data)) as archive:
        extract(archive, dest)


def apply_edit(root):
    path = root / EDIT_FILE
    text = path.read_bytes().decode('utf-8')
    count = text.count(EDIT_FROM)
    if count != 1:
        raise RuntimeError('edit target occurs %d times in %s' % (count, EDIT_FILE))
    before = sha256_file(path)
    path.write_bytes(text.replace(EDIT_FROM, EDIT_TO, 1).encode('utf-8'))
    return {'file': EDIT_FILE, 'from': EDIT_FROM, 'to': EDIT_TO, 'occurrences': 1,
            'sha256_before': before, 'sha256_after': sha256_file(path)}


def write_tar(source, destination):
    """Deterministic uncompressed tar of a directory: sorted names, zero mtimes, zero ownership."""
    def normalize(info):
        info.mtime = 0
        info.uid = info.gid = 0
        info.uname = info.gname = ''
        return info
    with tarfile.open(destination, 'w', format=tarfile.USTAR_FORMAT) as archive:
        for base, dirs, files in os.walk(source, followlinks=False):
            dirs.sort()
            for name in sorted(dirs + files):
                path = Path(base) / name
                if path.is_symlink():
                    raise RuntimeError('cache contains a symlink: ' + str(path))
                rel = path.relative_to(source).as_posix()
                info = normalize(archive.gettarinfo(str(path), arcname=rel))
                if path.is_dir():
                    archive.addfile(info)
                else:
                    with open(path, 'rb') as stream:
                        archive.addfile(info, stream)


def cache_path(guard, tool):
    # gokaiju: a cache directory. gomutants: a single JSON cache file (see compare.sh).
    return guard.runtime / 'cache' / (tool if tool == 'gokaiju' else 'gomutants-cache.json')


def content_digest(guard, tool, target):
    """Digest of the cache as it is on disk now (the same bytes the seed digest covers)."""
    if tool == 'gokaiju':
        scratch = guard.runtime / 'verify.tar'
        write_tar(target, scratch)
        digest = sha256_file(scratch)
        scratch.unlink()
        return digest
    return sha256_file(target)


def cache_snapshot(guard, tool, destination):
    """Save the seed cache as bytes; return (sha256, file count, byte count)."""
    target = cache_path(guard, tool)
    if tool == 'gokaiju':
        files = [p for p in target.rglob('*') if p.is_file()]
        total = sum(p.stat().st_size for p in files)
        if not files or total == 0:
            raise RuntimeError('seed cache empty: ' + tool)
        write_tar(target, destination)
        return sha256_file(destination), len(files), total
    if not target.is_file() or target.stat().st_size == 0:
        raise RuntimeError('seed cache file missing or empty: ' + tool)
    shutil.copyfile(target, destination)
    return sha256_file(destination), 1, target.stat().st_size


def reset_cache(guard, tool):
    target = cache_path(guard, tool)
    if target.is_dir():
        shutil.rmtree(target)
    elif target.exists():
        target.unlink()
    target.parent.mkdir(parents=True, exist_ok=True)


def private_seed_member(member, dest):
    # The standard data filter deliberately discards directory modes. Restore
    # only the private modes the cache store uses, after path validation.
    checked = tarfile.data_filter(member, dest)
    if member.isdir() and member.mode == 0o700:
        return checked.replace(mode=0o700, deep=False)
    if member.isfile() and member.mode == 0o600:
        return checked
    raise ValueError('unexpected entry type or permissions in private cache seed')


def restore_seed(guard, tool):
    seed = SEEDS[tool]
    if sha256_file(seed['archive']) != seed['sha256']:
        raise RuntimeError('seed archive digest mismatch before restore: ' + tool)
    reset_cache(guard, tool)
    target = cache_path(guard, tool)
    if tool == 'gokaiju':
        target.mkdir(mode=0o700)
        with tarfile.open(seed['archive']) as archive:
            archive.extractall(target, filter=private_seed_member)
    else:
        shutil.copyfile(seed['archive'], target)
    restored = content_digest(guard, tool, target)
    if restored != seed['sha256']:
        raise RuntimeError('restored cache content digest mismatch: ' + tool)
    return restored


def tool_env(guard, cwd):
    # GOMODCACHE stays inherited: the preprovisioned toolchain and deps live there.
    # GOPROXY=off forbids network fetches; GOCACHE/GOTMPDIR are private (guard.environment).
    base = {**os.environ, 'GOTOOLCHAIN': TOOLCHAIN, 'GOWORK': 'off', 'GOPROXY': 'off',
            'GOFLAGS': GOFLAGS}
    env = guard.environment(base)
    env['PWD'] = str(cwd)
    return env


def tool_argv(guard, tool, report, cache_on):
    if tool == 'gokaiju':
        argv = [str(GOKAIJU_BIN), '--workers', '1']
        if cache_on:
            argv += ['--cache', '--cache-dir', str(cache_path(guard, tool))]
        return argv + ['-o', str(report), *PKGS]
    cache_flag = '-cache=' + str(cache_path(guard, tool)) if cache_on else '--cache=off'
    return [str(GOMUTANTS_BIN), '-workers', '1', cache_flag, '-quiet',
            '-only=' + MUTATORS, '-output', str(report), *PKGS]


class Run:
    def __init__(self, guard, sensors, out):
        self.guard = guard
        self.sensors = sensors
        self.out = out

    def invoke(self, argv, cwd, prefix, scenario, expected, timed=True, seed_sha=None):
        if manifest(cwd) != expected:
            raise RuntimeError('source tree changed before invocation: ' + str(cwd))
        COUNTER[0] += 1
        timing = self.guard.runtime / 'timing' / ('%03d.json' % COUNTER[0])
        timing.parent.mkdir(exist_ok=True)
        command = ([sys.executable, str(SELF), '--wrap', str(timing), '--', *argv]
                   if timed else list(argv))
        env = tool_env(self.guard, cwd)
        log_path = prefix.with_name(prefix.name + '.log')
        log_path.parent.mkdir(parents=True, exist_ok=True)
        self.sensors.label = prefix.relative_to(self.out).as_posix()
        with log_path.open('wb') as log:
            record = self.guard.run(command, cwd, env, log, TIMEOUT, lambda: INTERRUPTED[0])
        if manifest(cwd) != expected:
            raise RuntimeError('source tree changed during invocation: ' + str(cwd))
        if record['exit'] != 0:
            raise RuntimeError('invocation exited %s: %s' % (record['exit'], prefix))
        native = {}
        if timed:
            if not record['conditions']['speed_claims_valid']:
                raise RuntimeError('speed claim invalid (load/clock): ' + str(prefix))
            native = json.loads(timing.read_text())
            if native['returncode'] != 0:
                raise RuntimeError('native returncode %s: %s' % (native['returncode'], prefix))
        INVOCATIONS.append((record['started_unix'], record['finished_unix']))
        return {
            'scenario': scenario, 'argv': argv, 'shell_command': ' '.join(argv), 'cwd': str(cwd),
            'timed': timed, 'seconds': native.get('seconds'),
            'native_monotonic_start_ns': native.get('monotonic_start_ns'),
            'native_monotonic_end_ns': native.get('monotonic_end_ns'),
            'native_returncode': native.get('returncode'), 'exit': record['exit'],
            'seed_sha256': seed_sha, 'tree_manifest_sha256': manifest_digest(expected),
            'environment': self.guard.runtime_environment,
            'guard': {k: v for k, v in record.items() if k != 'safety_samples'},
        }


def save_meta(prefix, meta):
    write_json(prefix.with_name(prefix.name + '.meta.json'), meta)


def scenario(runner, guard, out, name, cwd, expected, seed_from_nochange):
    base = out / name
    warm = runner.invoke(['go', 'test', '-count=1', *PKGS], cwd, base / 'warm-test', name,
                         expected, timed=False)
    save_meta(base / 'warm-test', warm)
    for tool in TOOLS:
        prefix = base / tool / 'off'
        save_meta(prefix, runner.invoke(tool_argv(guard, tool, base / tool / 'off.json', False),
                                        cwd, prefix, name, expected))
    if not seed_from_nochange:
        for tool in TOOLS:
            reset_cache(guard, tool)
            target = cache_path(guard, tool)
            prefix = base / tool / 'seed'
            meta = runner.invoke(tool_argv(guard, tool, base / tool / 'seed.json', True),
                                 cwd, prefix, name, expected)
            archive = base / tool / ('seed-cache.tar' if tool == 'gokaiju' else 'seed-cache.json')
            digest, files, total = cache_snapshot(guard, tool, archive)
            SEEDS[tool] = {'archive': archive, 'sha256': digest}
            meta.update({'seed_sha256': digest, 'seed_files': files, 'seed_bytes': total,
                         'seed_archive': str(archive.relative_to(out))})
            save_meta(prefix, meta)
    for trial in range(1, TRIALS + 1):
        order = TOOLS if trial % 2 == 1 else TOOLS[::-1]
        for tool in order:
            sha = restore_seed(guard, tool)
            prefix = base / tool / ('run%d' % trial)
            meta = runner.invoke(tool_argv(guard, tool, base / tool / ('run%d.json' % trial), True),
                                 cwd, prefix, name, expected, seed_sha=sha)
            save_meta(prefix, meta)


SLEEP_CATEGORY = re.compile(r'^(?:Maintenance\s+)?(Sleep|DarkWake|Wake)\b')


def check_sleep(out):
    start = min(a for a, _ in INVOCATIONS) - 2
    end = max(b for _, b in INVOCATIONS) + 2
    # pmset flushes late: query only after the interval end is >=1 s in the past.
    delay = end + 1 - time.time()
    if delay > 0:
        time.sleep(delay)
    result = subprocess.run(['pmset', '-g', 'log'], capture_output=True, text=True, timeout=120)
    if result.returncode:
        raise RuntimeError('pmset -g log failed: ' + result.stderr.strip())
    pattern = re.compile(r'^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} [+-]\d{4})\s+(.*)$')
    stamps = []
    events = []
    for line in result.stdout.splitlines():
        match = pattern.match(line)
        if not match:
            continue
        when = datetime.datetime.strptime(match.group(1), '%Y-%m-%d %H:%M:%S %z').timestamp()
        stamps.append(when)
        text = match.group(2)
        # Match the event category only; assertions that merely mention Sleep are not events.
        if start <= when <= end and SLEEP_CATEGORY.match(text):
            events.append({'time': match.group(1), 'unix': when, 'line': text})
    covers = bool(stamps) and min(stamps) <= start and max(stamps) >= end
    write_json(out / 'sleep.json', {'checked': covers, 'interval_unix': [start, end],
                                    'margin_seconds': 2, 'parsed_lines': len(stamps),
                                    'log_covers_interval': covers, 'events': events})
    if not covers:
        raise RuntimeError('pmset log does not bracket the measurement interval')
    if events:
        raise RuntimeError('sleep/wake events inside measurement interval: %d' % len(events))


def wrap(timing, argv):
    start = time.monotonic_ns()
    returncode = subprocess.call(argv)
    end = time.monotonic_ns()
    Path(timing).write_text(json.dumps({'seconds': (end - start) / 1e9, 'monotonic_start_ns': start,
                                        'monotonic_end_ns': end, 'returncode': returncode}) + '\n')
    sys.exit(returncode if returncode >= 0 else 128 - returncode)


def close_trace(sensors):
    # An unclosed or failed trace is incomplete evidence, so the run cannot pass.
    try:
        sensors.close()
    except Exception as error:
        print('cache_pair: process-load trace not closed: ' + str(error), file=sys.stderr)
        return False
    return True


def main(clone, out):
    if sys.platform != 'darwin':
        raise SystemExit('cache_pair requires Darwin (pmset sleep evidence)')
    if not (clone.is_absolute() and out.is_absolute()):
        raise SystemExit('both paths must be absolute')
    if out.exists():
        raise SystemExit('output directory must not exist: ' + str(out))
    head, dirty = git_state(clone)
    if head != PIN or dirty:
        raise SystemExit('clone must be at %s and clean (head %s)' % (PIN, head))
    for binary in (GOKAIJU_BIN, GOMUTANTS_BIN):
        if not binary.is_file():
            raise SystemExit('missing tool binary: ' + str(binary))
    settings = settings_from_env(os.environ)
    if settings['workers'] != 1 or settings['gomaxprocs'] > 2:
        raise SystemExit('workers must be 1 and GOMAXPROCS at most 2')
    cpus = settings['logical_cpus']
    max_external = min(CEILING_LOAD, cpus / 2, settings.pop('max_load1'))
    # Pair runs gate on external CPU attribution only; host load1 is recorded and never rejects a run.
    # Environment may only tighten these limits, never loosen them.
    settings.update({
        'workers': 1,
        'min_free_bytes': max(settings['min_free_bytes'], FLOOR_FREE_BYTES),
        'max_runtime_bytes': min(settings['max_runtime_bytes'] or CEILING_RUNTIME_BYTES,
                                 CEILING_RUNTIME_BYTES),
        'max_external_cpu_cores': max_external,
    })
    out.mkdir()
    # Built before Guard: a failure here leaves no private runtime behind.
    sensors = ProcessSensors(out / PROCESS_TRACE)
    try:
        guard = Guard(out, out, settings, sensors=sensors)
    except BaseException:
        close_trace(sensors)
        raise
    status = 1
    try:
        runner = Run(guard, sensors, out)
        src = guard.runtime / 'src'
        materialize(clone, src)
        expected_nc = manifest(src)
        pre = out / 'preflight'
        go_version = runner.invoke(['go', 'version'], src, pre / 'go-version', 'preflight',
                                   expected_nc, timed=False)
        save_meta(pre / 'go-version', go_version)
        go_text = (pre / 'go-version.log').read_text()
        if TOOLCHAIN not in go_text:
            raise RuntimeError(TOOLCHAIN + ' toolchain not used')
        tool_info = {}
        for tool, binary in (('gokaiju', GOKAIJU_BIN), ('gomutants', GOMUTANTS_BIN)):
            prefix = pre / (tool + '-version-m')
            runner.invoke(['go', 'version', '-m', str(binary)], src, prefix, 'preflight',
                          expected_nc, timed=False)
            text = prefix.with_name(prefix.name + '.log').read_text()
            tool_info[tool] = {'path': str(binary), 'sha256': sha256_file(binary), 'go_version_m': text}
        if not re.search(r'^\s*mod\s+%s\s+%s(\s+h1:\S+)?\s*$'
                         % (re.escape(GOMUTANTS_MODULE), re.escape(GOMUTANTS_VERSION)),
                         tool_info['gomutants']['go_version_m'], re.M):
            raise RuntimeError('gomutants is not ' + GOMUTANTS_VERSION)
        def write_environment(edit_state, head_now, dirty_now):
            write_json(out / 'environment.json', {
                'commit': PIN, 'clone': str(clone), 'edit': edit_state, 'packages': PKGS,
                'workers': 1, 'gomaxprocs': settings['gomaxprocs'], 'go_flags': GOFLAGS,
                'gotoolchain': TOOLCHAIN, 'go_version': go_text.strip(), 'gowork': 'off',
                'goproxy': 'off', 'source_path': str(src), 'mutators': MUTATORS.split(','),
                'trials': TRIALS,
                'order_by_trial': [TOOLS if t % 2 else TOOLS[::-1] for t in range(1, TRIALS + 1)],
                'timeout_seconds': TIMEOUT, 'tools': tool_info, 'settings': guard.settings,
                'host': list(os.uname()), 'cpu_count': cpus, 'python': sys.version,
                'script_sha256': sha256_file(SELF),
                'process_load_trace': PROCESS_TRACE, 'process_attribution': PROCESS_ATTRIBUTION,
            })
        write_environment({'file': EDIT_FILE, 'from': EDIT_FROM, 'to': EDIT_TO,
                           'status': 'planned'}, *git_state(clone))
        # The --cache flag is exercised by the seed run itself; a missing flag fails there.
        scenario(runner, guard, out, 'nochange', src, expected_nc, seed_from_nochange=False)
        if manifest(src) != expected_nc:
            raise RuntimeError('source tree changed after nochange scenario')
        edit = apply_edit(src)
        write_environment(edit, *git_state(clone))
        expected_e = manifest(src)
        changed = sorted(k for k in set(expected_nc) | set(expected_e)
                         if expected_nc.get(k) != expected_e.get(k))
        if changed != [EDIT_FILE]:
            raise RuntimeError('edit changed unexpected files: %s' % changed)
        scenario(runner, guard, out, 'edit', src, expected_e, seed_from_nochange=True)
        check_sleep(out)
        head_end, dirty_end = git_state(clone)
        if head_end != PIN or dirty_end:
            raise RuntimeError('input clone changed during run')
        write_environment(edit, *git_state(clone))
        status = 0
    except (SafetyAbort, RuntimeError, OSError, ValueError, InterruptedError,
            subprocess.SubprocessError) as error:
        guard.evidence(out / 'error.json', {'error': str(error),
                                           'safety_abort': isinstance(error, SafetyAbort),
                                           'interrupted_signal': INTERRUPTED[0]})
        print('cache_pair: ' + str(error), file=sys.stderr)
        status = 128 + INTERRUPTED[0] if INTERRUPTED[0] else 1
    finally:
        trace_closed = close_trace(sensors)
        cleanup = guard.close()
        if (guard.failure is not None or guard.evidence_errors or not cleanup['removed']
                or not trace_closed):
            status = status or 1
        print('cache_pair evidence: ' + str(out), flush=True)
    return status


def _on_signal(number, _frame):
    INTERRUPTED[0] = number


if __name__ == '__main__':
    if len(sys.argv) > 1 and sys.argv[1] == '--wrap':
        if len(sys.argv) < 5 or sys.argv[3] != '--':
            raise SystemExit(2)
        wrap(sys.argv[2], sys.argv[4:])
    if len(sys.argv) != 3:
        print('usage: python3 bench/cache_pair.py PINNED_CLONE NEW_OUTPUT_DIR', file=sys.stderr)
        raise SystemExit(2)
    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, _on_signal)
    raise SystemExit(main(Path(sys.argv[1]), Path(sys.argv[2])))
