"""Injected resource readings; real children only sleep, never build or stress."""

import errno
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from additional_safety import GIB, Guard, OwnedProcess, SafetyAbort, Sensors, restore_source, settings_from_env


class InjectedSensors:
    def __init__(self, ready=None, violation=None):
        self.ready = ready
        self.violation = violation
        self.calls = 0
        self.size_calls = 0

    def sample(self, paths):
        self.calls += 1
        sample = {'load1': 0.0, 'free_bytes': {str(path): 16 * GIB for path in paths},
                  'mac_pressure_level': 1}
        if self.violation and (self.ready is None or self.ready.exists()):
            if self.violation == 'sensor_failure':
                raise OSError('injected sensor unavailable')
            if self.violation == 'pressure':
                sample['mac_pressure_level'] = 2
            elif self.violation == 'disk':
                sample['free_bytes'][str(paths[0])] = 8 * GIB - 1
            elif self.violation == 'result_disk':
                sample['free_bytes'][str(paths[1])] = 8 * GIB - 1
            elif self.violation == 'runtime_disk':
                sample['free_bytes'][str(paths[2])] = 8 * GIB - 1
            elif self.violation == 'load':
                sample['load1'] = (os.cpu_count() or 1) + 1
            elif self.violation == 'linux_memory':
                del sample['mac_pressure_level']
                sample.update({'linux_mem_total_bytes': 1000, 'linux_mem_available_bytes': 199})
            elif self.violation == 'missing_memory':
                del sample['mac_pressure_level']
        return sample

    def runtime_bytes(self, runtime):
        self.size_calls += 1
        return (8 * GIB if self.violation == 'size' and
                (self.ready is None or self.ready.exists()) else 0)


_SLEEPING_FAMILY = '''
import json, os, pathlib, signal, subprocess, sys, time
ready, source, raw = map(pathlib.Path, sys.argv[1:])
child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)'])
def stop(number, frame):
    child.terminate()
    child.wait(timeout=2)
    raise SystemExit(0)
signal.signal(signal.SIGTERM, stop)
source.write_text('mutated')
raw.write_text('native raw evidence')
ready.write_text(json.dumps({'parent': os.getpid(), 'child': child.pid,
                            'nice': os.getpriority(os.PRIO_PROCESS, 0)}))
try:
    time.sleep(30)
finally:
    if child.poll() is None:
        child.terminate()
    child.wait(timeout=2)
'''


class SafetyTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(dir=Path('/tmp').resolve())
        self.root = Path(self.temporary.name).resolve()
        self.result = self.root / 'results'
        self.source = self.root / 'source'
        self.result.mkdir()
        self.source.mkdir()
        self.runtime_parent = self.root / 'os-temp'
        self.runtime_parent.mkdir()
        self.guards = []

    def tearDown(self):
        for guard in self.guards:
            if guard.cleanup is None:
                guard.close()
        self.temporary.cleanup()

    def guard(self, sensors=None):
        settings = settings_from_env({})
        # Only test cadence changes; production intervals remain fixed 1s/5s.
        settings['sample_interval_seconds'] = 0.05
        settings['size_interval_seconds'] = 0.1
        guard = Guard(self.result, self.source, settings, sensors or InjectedSensors(),
                      runtime_parent=self.runtime_parent)
        self.guards.append(guard)
        return guard

    def family(self, guard):
        ready = self.result / 'ready.json'
        source = self.source / 'original.txt'
        raw = self.result / 'raw.json'
        command = [sys.executable, '-c', _SLEEPING_FAMILY, str(ready), str(source), str(raw)]
        return ready, source, raw, command

    def run_command(self, guard, command):
        with (self.result / 'native.log').open('wb') as logfile:
            return guard.run(command, self.source, guard.environment(os.environ), logfile, timeout=5)

    def assert_family_gone(self, guard, ready):
        self.assertTrue(ready.exists(), 'the harmless real child must actually have run')
        pids = json.loads(ready.read_text())
        observed = guard.owners[0].identities
        self.assertIn(pids['parent'], observed)
        self.assertIn(pids['child'], observed)
        self.assertGreaterEqual(pids['nice'], 10)
        self.assertTrue(guard.owners[0].proven_gone)
        self.assertEqual(guard.owners[0].remaining, [])
        self.assertIsNotNone(guard.owners[0].process.poll())
        for name in ('parent', 'child'):
            with self.assertRaises(ProcessLookupError):
                os.kill(pids[name], 0)

    def test_removed_build_subdirectory_during_size_scan(self):
        walk = os.walk
        def removing_walk(root, **kwargs):
            vanished = Path(root) / 'go-build-removed'
            vanished.mkdir()
            vanished.rmdir()
            kwargs['onerror'](FileNotFoundError(errno.ENOENT, 'removed during scan', str(vanished)))
            yield from walk(root, **kwargs)
        (self.result / 'retained').write_bytes(b'123')
        with mock.patch('additional_safety.os.walk', removing_walk):
            self.assertEqual(Sensors().runtime_bytes(self.result), 3)

    def test_defaults_and_stricter_overrides_only(self):
        settings = settings_from_env({})
        self.assertEqual((settings['workers'], settings['gomaxprocs']), (1, 2))
        self.assertEqual((settings['sample_interval_seconds'], settings['size_interval_seconds']), (1, 5))
        self.assertEqual(settings['min_free_bytes'], 8 * GIB)
        self.assertIsNone(settings['max_runtime_bytes'])
        self.assertEqual(settings_from_env({'WORKERS': '2', 'GOMAXPROCS': '1'})['workers'], 2)
        self.assertEqual(settings_from_env({'BENCH_MIN_FREE_GIB': '9999'})['min_free_bytes'], 9999 * GIB)
        for environment in ({'WORKERS': '3'}, {'GOMAXPROCS': '3'}, {'WORKERS': '0'},
                            {'BENCH_MIN_FREE_GIB': '7'}, {'BENCH_MAX_RUNTIME_GIB': '0'},
                            {'BENCH_MIN_MEM_AVAILABLE_FRACTION': '0.19'},
                            {'BENCH_MAX_LOAD1': str((os.cpu_count() or 1) + 1)},
                            {'BENCH_MIN_FREE_GIB': 'nan'}, {'BENCH_MIN_FREE_GIB': 'inf'}):
            with self.subTest(environment=environment), self.assertRaises(ValueError):
                settings_from_env(environment)

    def test_runtime_budget_respects_reserve_and_configured_ceiling(self):
        for reserve, cap, expected in [(15.5, 4, 0), (10, 6, 5.5), (8, 4, 4)]:
            guard = self.guard()
            guard.settings.update(settings_from_env({'BENCH_MAX_RUNTIME_GIB': str(cap), 'BENCH_MIN_FREE_GIB': str(reserve)}))
            if expected:
                guard.check()
                self.assertEqual(guard.settings['max_runtime_bytes'], expected * GIB)
            else:
                with self.assertRaisesRegex(SafetyAbort, 'no_runtime_budget'):
                    guard.check()

    def test_admission_refusal_spawns_nothing(self):
        guard = self.guard(InjectedSensors(violation='disk'))
        ready, source, raw, command = self.family(guard)
        with self.assertRaises(SafetyAbort) as caught:
            self.run_command(guard, command)
        self.assertEqual(caught.exception.reason, 'free_disk_below_minimum')
        self.assertEqual(guard.owners, [])
        self.assertFalse(ready.exists())
        self.assertFalse(raw.exists())
        self.assertNotEqual(guard.last_command['exit'], 0)

    def test_admission_sensor_failure_spawns_nothing(self):
        guard = self.guard(InjectedSensors(violation='sensor_failure'))
        ready, source, raw, command = self.family(guard)
        with self.assertRaises(SafetyAbort) as caught:
            self.run_command(guard, command)
        self.assertTrue(caught.exception.reason.startswith('sensor_failure'))
        self.assertEqual(guard.owners, [])
        self.assertFalse(ready.exists())

    def test_successful_command_reaps_leader_before_runtime_cleanup(self):
        guard = self.guard()
        script = ('import os,pathlib; '
                  'pathlib.Path(os.environ[\"GOCACHE\"],\"tiny\").write_bytes(b\"abc\"); '
                  'print(\"harmless success\")')
        record = self.run_command(guard, [sys.executable, '-c', script])
        self.assertEqual(record['exit'], 0)
        self.assertEqual(record['process_exit'], 0)
        self.assertIsNone(record['abort_reason'])
        self.assertTrue(record['descendants_proven_gone'])
        self.assertEqual(record['cleanup_process_groups'], [])
        self.assertTrue(guard.close()['removed'])
        self.assertIn('harmless success', (self.result / 'native.log').read_text())

    def test_runtime_violation_aborts_whole_invocation_and_owned_children(self):
        reasons = {'pressure': 'memory_pressure', 'linux_memory': 'memory_pressure',
                   'disk': 'free_disk_below_minimum', 'result_disk': 'free_disk_below_minimum',
                   'runtime_disk': 'free_disk_below_minimum',
                   'load': 'load_above_maximum', 'size': 'runtime_size_above_maximum',
                   'sensor_failure': 'sensor_failure', 'missing_memory': 'sensor_failure'}
        for violation, reason in reasons.items():
            with self.subTest(violation=violation), tempfile.TemporaryDirectory(dir=self.root) as temporary:
                result, source = Path(temporary) / 'results', Path(temporary) / 'source'
                result.mkdir()
                source.mkdir()
                ready = result / 'ready.json'
                settings = settings_from_env({})
                settings.update({'sample_interval_seconds': 0.05, 'size_interval_seconds': 0.1})
                sensors = InjectedSensors(ready, violation)
                guard = Guard(result, source, settings, sensors, runtime_parent=self.runtime_parent)
                self.guards.append(guard)
                command = [sys.executable, '-c', _SLEEPING_FAMILY, str(ready),
                           str(source / 'original.txt'), str(result / 'raw.json')]
                reached_next_tool = False
                try:
                    with self.assertRaises(SafetyAbort) as caught:
                        # Match the driver: ordinary command errors can skip a
                        # tool, but a safety exception must escape this handler.
                        for tool in ('first', 'must-not-run'):
                            try:
                                if tool == 'must-not-run':
                                    reached_next_tool = True
                                with (result / 'native.log').open('wb') as logfile:
                                    guard.run(command, source, guard.environment(os.environ), logfile, 5)
                            except Exception:
                                continue
                    self.assertTrue(caught.exception.reason.startswith(reason))
                    self.assertFalse(reached_next_tool)
                    self.assertEqual(len(guard.owners), 1)
                    self.assert_family_gone(guard, ready)
                    self.assertEqual((result / 'raw.json').read_text(), 'native raw evidence')
                    self.assertGreaterEqual(sensors.calls, 2)
                    with self.assertRaises(SafetyAbort):
                        guard.check()
                finally:
                    cleanup = guard.close()
                self.assertTrue(cleanup['removed'])
                evidence = json.loads((result / 'safety.json').read_text())
                self.assertTrue(evidence['failure'].startswith(reason))
                self.assertTrue(evidence['samples'])
                self.assertTrue((result / 'raw.json').exists())
                self.assertTrue(source.exists())

    def test_isolated_cache_cleanup_never_touches_inherited_directories(self):
        guard = self.guard()
        inherited = self.root / 'shared'
        inherited.mkdir()
        sentinel = inherited / 'keep'
        sentinel.write_text('shared cache/module cache/tmp')
        environment = guard.environment({'GOCACHE': str(inherited), 'GOMODCACHE': str(inherited),
                                         'TMPDIR': str(inherited), 'GOTMPDIR': str(inherited)})
        self.assertEqual(environment['GOMODCACHE'], str(inherited))
        self.assertEqual(environment['GOMAXPROCS'], '2')
        self.assertEqual(environment['GOCACHE'], str(guard.runtime / 'gocache'))
        self.assertEqual(environment['TMPDIR'], str(guard.runtime / 'tmp'))
        self.assertEqual(environment['GOTMPDIR'], environment['TMPDIR'])
        (guard.runtime / 'gocache' / 'cache').write_bytes(b'abc')
        (guard.runtime / 'tmp' / 'outside-link').symlink_to(inherited, target_is_directory=True)
        (self.result / 'bin').mkdir()
        (self.result / 'native.json').write_text('retained')
        cleanup = guard.close()
        self.assertTrue(cleanup['removed'])
        self.assertGreaterEqual(cleanup['bytes_removed'], 3)
        self.assertEqual(sentinel.read_text(), 'shared cache/module cache/tmp')
        self.assertTrue((self.result / 'bin').is_dir())
        self.assertTrue((self.result / 'native.json').is_file())
        self.assertTrue(self.source.is_dir())

    def test_cleanup_rejects_replaced_runtime_identity_or_symlink(self):
        for replacement in ('directory', 'symlink'):
            with self.subTest(replacement=replacement), tempfile.TemporaryDirectory(dir=self.root) as temporary:
                result, source = Path(temporary) / 'results', Path(temporary) / 'source'
                result.mkdir()
                source.mkdir()
                guard = Guard(result, source, settings_from_env({}), InjectedSensors(),
                              runtime_parent=self.runtime_parent)
                self.guards.append(guard)
                old_runtime = self.runtime_parent / ('original-' + guard.runtime.name)
                guard.runtime.rename(old_runtime)
                outside = Path(temporary) / 'outside'
                outside.mkdir()
                (outside / 'keep').write_text('do not delete')
                if replacement == 'directory':
                    guard.runtime.mkdir()
                else:
                    guard.runtime.symlink_to(outside, target_is_directory=True)
                cleanup = guard.close()
                self.assertFalse(cleanup['removed'])
                self.assertTrue(old_runtime.is_dir())
                self.assertEqual((outside / 'keep').read_text(), 'do not delete')

    def test_cleanup_retains_runtime_when_descendants_unproven(self):
        guard = self.guard()
        owner = mock.Mock(proven_gone=False, remaining=[12345])
        guard.owners.append(owner)
        cleanup = guard.close()
        self.assertFalse(cleanup['removed'])
        self.assertTrue(guard.runtime.is_dir())
        self.assertFalse(cleanup['descendants_proven_gone'])

    def test_production_tempfixture_does_not_inherit_checkout_module(self):
        (self.root / 'go.mod').write_text('module example.com/checkout\n')
        (self.root / 'go.work').write_text('go 1.25.0\n')
        inherited_tmp = self.result / 'inherited-tmp'
        inherited_tmp.mkdir()
        with mock.patch.dict(os.environ, {'TMPDIR': str(inherited_tmp)}), \
                mock.patch('additional_safety.tempfile.gettempdir', side_effect=AssertionError('inherited temp root')):
            guard = Guard(self.result, self.source, settings_from_env({}), InjectedSensors())
        self.guards.append(guard)
        self.assertEqual(guard.runtime.parent, Path('/tmp').resolve())
        self.assertEqual(guard.runtime, guard.runtime.resolve())
        self.assertFalse(guard.runtime.is_relative_to(self.root))
        environment = guard.environment(os.environ)
        with tempfile.TemporaryDirectory(dir=environment['TMPDIR']) as fixture:
            fixture = Path(fixture)
            (fixture / 'main.go').write_text('package main\nfunc main() {}\n')
            for ancestor in (fixture, *fixture.parents):
                self.assertFalse((ancestor / 'go.mod').exists())
                self.assertFalse((ancestor / 'go.work').exists())
        sample = guard.check(force_size=True)
        self.assertEqual(set(sample['free_bytes']), {str(self.source), str(self.result), str(guard.runtime)})
        runtime = guard.runtime
        self.assertTrue(guard.close()['removed'])
        self.assertFalse(runtime.exists())
        evidence = json.loads((self.result / 'safety.json').read_text())
        self.assertEqual(evidence['runtime_cleanup']['path'], str(runtime))
        self.assertEqual(evidence['runtime_cleanup']['parent'], str(Path('/tmp').resolve()))

    def test_contaminated_temp_parent_or_ancestor_is_refused_without_creation(self):
        for marker in ('go.mod', 'go.work'):
            for through_alias in (False, True):
                with self.subTest(marker=marker, through_alias=through_alias), \
                        tempfile.TemporaryDirectory(dir=self.root) as temporary:
                    module = Path(temporary) / 'module'
                    parent = module / 'temp-root'
                    parent.mkdir(parents=True)
                    (module / marker).write_text('preserve marker')
                    selected = parent
                    if through_alias:
                        selected = Path(temporary) / 'alias'
                        selected.symlink_to(parent, target_is_directory=True)
                    with self.assertRaises(SafetyAbort):
                        Guard(self.result, self.source, settings_from_env({}), InjectedSensors(),
                              runtime_parent=selected)
                    self.assertEqual(list(parent.iterdir()), [])
                    self.assertEqual((module / marker).read_text(), 'preserve marker')

    def test_module_marker_on_selected_temp_root_including_broken_symlink_is_refused(self):
        for marker in ('go.mod', 'go.work'):
            for broken_symlink in (False, True):
                with self.subTest(marker=marker, broken_symlink=broken_symlink), \
                        tempfile.TemporaryDirectory(dir=self.runtime_parent) as temporary:
                    parent = Path(temporary)
                    candidate = parent / marker
                    if broken_symlink:
                        candidate.symlink_to(parent / 'missing-marker-target')
                    else:
                        candidate.write_text('preserve root marker')
                    with self.assertRaises(SafetyAbort):
                        Guard(self.result, self.source, settings_from_env({}), InjectedSensors(),
                              runtime_parent=parent)
                    self.assertEqual([path.name for path in parent.iterdir()], [marker])

    def test_new_module_contamination_aborts_admission_without_children(self):
        guard = self.guard()
        marker = self.runtime_parent / 'go.work'
        marker.write_text('preserve workspace')
        with self.assertRaises(SafetyAbort):
            self.run_command(guard, [sys.executable, '-c', 'raise SystemExit(0)'])
        self.assertIsNotNone(guard.failure)
        self.assertEqual(guard.owners, [])
        self.assertTrue(guard.close()['removed'])
        self.assertEqual(marker.read_text(), 'preserve workspace')

    def test_changed_temp_parent_or_result_identity_prevents_cleanup(self):
        for changed in ('runtime_parent', 'result'):
            with self.subTest(changed=changed), tempfile.TemporaryDirectory(dir=self.root) as temporary:
                root = Path(temporary)
                result, source, parent = root / 'result', root / 'source', root / 'os-temp'
                for directory in (result, source, parent):
                    directory.mkdir()
                guard = Guard(result, source, settings_from_env({}), InjectedSensors(), runtime_parent=parent)
                self.guards.append(guard)
                original = parent if changed == 'runtime_parent' else result
                retained = root / ('retained-' + original.name)
                original.rename(retained)
                original.mkdir()
                (original / 'keep').write_text('replacement is not owned')
                with self.assertRaises(SafetyAbort):
                    guard.check()
                cleanup = guard.close()
                self.assertFalse(cleanup['removed'])
                self.assertEqual((original / 'keep').read_text(), 'replacement is not owned')
                runtime = retained / guard.runtime.name if changed == 'runtime_parent' else guard.runtime
                self.assertTrue(runtime.is_dir())

    def test_existing_runtime_is_never_adopted(self):
        existing = self.runtime_parent / 'gokaiju-additional-existing'
        existing.mkdir()
        (existing / 'keep').write_text('not owned')
        guard = self.guard()
        self.assertNotEqual(guard.runtime, existing)
        self.assertTrue(guard.close()['removed'])
        self.assertEqual((existing / 'keep').read_text(), 'not owned')

    def test_write_failure_cannot_skip_child_cleanup_or_source_restoration(self):
        ready = self.result / 'ready.json'
        guard = self.guard(InjectedSensors(ready, 'pressure'))
        ready, source, raw, command = self.family(guard)
        baseline = self.result / 'baseline'
        baseline.mkdir()
        source.write_text('original')
        (baseline / source.name).write_text('original')
        manifest = lambda directory: {path.name: path.read_text() for path in Path(directory).iterdir()
                                      if path.is_file()}
        expected = manifest(baseline)
        failed_writes = []

        def failing_writer(path, value):
            self.assertTrue(guard.owners[0].proven_gone)
            failed_writes.append(str(path))
            raise OSError(errno.ENOSPC, 'injected evidence write failure')

        with mock.patch('additional_safety.sys.stderr'):
            with self.assertRaises(SafetyAbort):
                try:
                    self.run_command(guard, command)
                finally:
                    guard.evidence(self.result / 'native.command.json', guard.last_command, failing_writer)
                    errors = restore_source(self.source, baseline, expected, manifest, failing_writer)
            self.assertEqual(len(errors), 2)
            self.assertEqual(source.read_text(), 'original')
            self.assert_family_gone(guard, ready)
            self.assertEqual(raw.read_text(), 'native raw evidence')
            self.assertEqual(len(failed_writes), 3)
            # A full evidence volume must still allow runtime removal; the
            # fallback remains available on stderr after process control.
            with mock.patch.object(Path, 'write_text', side_effect=OSError(errno.ENOSPC, 'full')):
                cleanup = guard.close()
            self.assertTrue(cleanup['removed'])
            self.assertTrue(guard.evidence_errors)

    def test_unrelated_real_process_survives_guard_cleanup(self):
        unrelated = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)'])
        try:
            ready = self.result / 'ready.json'
            guard = self.guard(InjectedSensors(ready, 'pressure'))
            ready, source, raw, command = self.family(guard)
            with self.assertRaises(SafetyAbort):
                self.run_command(guard, command)
            self.assert_family_gone(guard, ready)
            guard.close()
            self.assertIsNone(unrelated.poll())
        finally:
            unrelated.terminate()
            unrelated.wait(timeout=3)

    def test_term_resistant_real_child_is_killed_before_evidence(self):
        ready = self.result / 'ready.json'
        guard = self.guard(InjectedSensors(ready, 'pressure'))
        script = ('import pathlib,signal,sys,time; '
                  'signal.signal(signal.SIGTERM, signal.SIG_IGN); '
                  'pathlib.Path(sys.argv[1]).write_text(\"ready\"); time.sleep(30)')
        with self.assertRaises(SafetyAbort):
            self.run_command(guard, [sys.executable, '-c', script, str(ready)])
        self.assertTrue(ready.exists())
        self.assertTrue(guard.owners[0].proven_gone)
        self.assertEqual(guard.last_command['process_exit'], -signal.SIGKILL)
        self.assertTrue(guard.last_command['cleanup_process_groups'])

    def test_recycled_birth_identity_never_authorizes_group_signaling(self):
        owner = OwnedProcess(mock.Mock(pid=12345))
        owner.identities = {12345: 'original birth'}
        table = {12345: (1, 12345, 'different birth')}
        with mock.patch('additional_safety.process_table', return_value=table), \
                mock.patch('additional_safety.os.killpg') as kill:
            owner.signal(owner.observe(), signal.SIGTERM)
        kill.assert_not_called()
        self.assertEqual(owner.remaining, [])

    def test_size_sensor_does_not_follow_symlink_targets(self):
        runtime = self.root / 'runtime'
        runtime.mkdir()
        outside = self.root / 'outside'
        outside.mkdir()
        (outside / 'large').write_bytes(b'x' * 1024)
        link = runtime / 'link'
        link.symlink_to(outside, target_is_directory=True)
        self.assertEqual(Sensors().runtime_bytes(runtime), link.lstat().st_size)


if __name__ == '__main__':
    unittest.main()
