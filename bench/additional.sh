#!/usr/bin/env bash
# Native, unequal-workload comparisons; never apply historical speedup gates.
# Entry points: --prepare, --smoke, [TARGET], --rerun cobra|uuid.
# TOOLS=gokaiju,avito,gomu,ooze RUNS=3 WORKERS=1 MUTANT_TIMEOUT=30
# INVOCATION_TIMEOUT=1800 (seconds). All evidence goes to a fresh UTC directory.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$ROOT/bench/targets.sh"
# Python supplies monotonic clocks, guarded process groups, and byte-exact source
# snapshots on both macOS and Linux, without depending on GNU timeout/setsid.
exec python3 - "$ROOT" "$TARGETS" "$@" <<'PY'
import collections
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import sys
import tempfile

ROOT = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ROOT / 'bench'))
from additional_safety import Guard, SafetyAbort, restore_source, settings_from_env
TARGETS = {row[0]: row[1:] for line in sys.argv[2].splitlines()
           if line.strip() for row in [line.split('|')]}
ARGS = sys.argv[3:]
ALL_TOOLS = ['gokaiju', 'avito', 'gomu', 'ooze']
PINS = {
    'avito': ('https://github.com/avito-tech/go-mutesting', 'v2.3.1',
              '48d0401f00fbfb9502adc2c5138497ad8ccfafb9', './cmd/go-mutesting'),
    'gomu': ('https://github.com/sivchari/gomu', 'v0.3.0',
             '60d864a19333b8147bac82b20bfc86bf409a8331', './cmd/gomu'),
}
OOZE_COMMIT = '87c15dcb180492ba96f30278efc0146dd248f09b'
OOZE_VERSION = 'v0.2.1-0.20260819134008-87c15dcb1804'
EDITS = {
    'cobra': ('command.go', 'if len(missingFlagNames) > 0 {', 'if 0 < len(missingFlagNames) {'),
    'uuid': ('uuid.go', 'if len(s) == 36 {', 'if 36 == len(s) {'),
}
LIMITATIONS = [
    'Native operator sets differ: times are descriptive, not equal-work speedup rankings.',
    'Avito is serial (no native workers flag); requested workers apply only to the other tools.',
    'Avito arithmetic/base and expression/comparison only; exact disable names are archived.',
    'Avito native killed can include compilation failures; retain native logs and adapter limitations.',
    'Gomu uses every native operator; an archived supported .gomuignore excludes selected-package subdirectories.',
    'Ooze uses native arithmetic, comparison, comparisoninvert; external-test observation overhead is timed.',
    'New tools use a fixed mutant timeout; gokaiju uses its adaptive coefficient 10 plus 2 seconds.',
    'High load, clock/sleep discontinuities, aborted invocations and child cleanup invalidate speed claims.',
    'Resource checks are sampled, not sandbox limits or a hard quota; short spikes and escaped descendants are not guaranteed contained.',
]
comparison_results = []


def usage():
    print('usage: bench/additional.sh [--prepare|--smoke|TARGET]\n'
          '       bench/additional.sh --rerun cobra|uuid\n'
          'TARGET: ' + ', '.join(TARGETS) + ', or gokaiju', file=sys.stderr)
    raise SystemExit(2)


mode = 'initial'
if ARGS and ARGS[0] in ('--prepare', '--smoke', '--rerun'):
    mode = ARGS.pop(0)[2:]
if mode in ('prepare', 'smoke'):
    if ARGS:
        usage()
    selected = []
elif mode == 'rerun':
    if len(ARGS) != 1 or ARGS[0] not in EDITS:
        usage()
    selected = ARGS
else:
    if len(ARGS) > 1:
        usage()
    choice = ARGS[0] if ARGS else ''
    selected = (list(TARGETS) if not choice else
                [n for n in TARGETS if n.startswith('gokaiju/')] if choice == 'gokaiju' else
                [choice] if choice in TARGETS else [])
    if not selected:
        usage()
tools = re.split(r'[\s,]+', os.environ.get('TOOLS', ','.join(ALL_TOOLS)).strip())
if not tools or any(t not in ALL_TOOLS for t in tools) or len(set(tools)) != len(tools):
    usage()
if mode == 'rerun':
    if 'TOOLS' in os.environ and tools != ['gomu']:
        print('--rerun measures Gomu only; use TOOLS=gomu or leave TOOLS unset', file=sys.stderr)
        raise SystemExit(2)
    tools = ['gomu']
# Smoke intentionally obeys TOOLS too, so an unavailable tool can be retried alone.

def positive_env(name, default):
    value = os.environ.get(name, str(default))
    if not value.isdigit() or int(value) <= 0:
        raise SystemExit(name + ' must be a positive integer number of seconds/count')
    return int(value)


RUNS = 1 if mode == 'smoke' else positive_env('RUNS', 3)
try:
    SAFETY_SETTINGS = settings_from_env(os.environ)
except (ValueError, SafetyAbort) as error:
    raise SystemExit(str(error))
WORKERS = SAFETY_SETTINGS['workers']
MUTANT_TIMEOUT = positive_env('MUTANT_TIMEOUT', 30)
OUTER_TIMEOUT = positive_env('INVOCATION_TIMEOUT', 1800)
TOOLCHAIN = 'go1.25.7'
if os.environ.get('TARGET_GOTOOLCHAIN', TOOLCHAIN) != TOOLCHAIN:
    raise SystemExit('additional comparisons pin TARGET_GOTOOLCHAIN=go1.25.7')
WORK = ROOT / 'bench/work/additional'
(WORK / 'results').mkdir(parents=True, exist_ok=True)
RESULT = Path(tempfile.mkdtemp(prefix=datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%SZ-'),
                              dir=WORK / 'results'))
SRC = WORK / 'src' / RESULT.name
BIN = RESULT / 'bin'
SRC.mkdir(parents=True)
BIN.mkdir()
print('additional results: ' + str(RESULT), flush=True)
guard = Guard(RESULT, SRC, SAFETY_SETTINGS)
SAFETY_SETTINGS = guard.settings
ENV = guard.environment({**os.environ, 'GOTOOLCHAIN': TOOLCHAIN})
interrupted = 0
owned_clones = set()

def archive_native(source, destination):
    if guard.evidence(destination, source, lambda path, origin: shutil.move(str(origin), str(path))):
        return destination
    # Retained SRC is on the report's filesystem even if RESULT is mounted
    # elsewhere. A rename here can preserve raw bytes after an ENOSPC copy.
    fallback = SRC / ('unarchived-' + hashlib.sha256(str(destination).encode()).hexdigest() + '-' + source.name)
    if guard.evidence(fallback, source, lambda path, origin: os.replace(origin, path)):
        guard.evidence(str(destination) + '-location.json', {'retained_at': str(fallback)})
        return fallback
    return source



def interrupted_by(number, frame):
    global interrupted
    interrupted = number


for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
    signal.signal(sig, interrupted_by)


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def sha(path):
    h = hashlib.sha256()
    with Path(path).open('rb') as f:
        for block in iter(lambda: f.read(1024 * 1024), b''):
            h.update(block)
    return h.hexdigest()


def run(command, cwd, prefix, extra=None, timeout=OUTER_TIMEOUT):
    prefix = Path(prefix)
    prefix.parent.mkdir(parents=True, exist_ok=True)
    command = [str(arg) for arg in command]
    environment = dict(ENV)
    environment['PWD'] = str(cwd)
    if extra:
        environment.update({k: str(v) for k, v in extra.items()})
    metadata = {
        'command': command, 'shell_command': shlex.join(command), 'cwd': str(cwd),
        'environment': {k: environment[k] for k in
                        ('GOFLAGS', 'GOTOOLCHAIN', 'PWD', 'GOCACHE', 'TMPDIR', 'GOTMPDIR', 'GOMAXPROCS')
                        if k in environment},
        'invocation_environment': extra or {}, 'outer_timeout_seconds': timeout,
        'safety_settings': SAFETY_SETTINGS,
    }
    guard.last_command = None
    try:
        with prefix.with_suffix('.log').open('wb') as logfile:
            return_record = guard.run(command, cwd, environment, logfile, timeout, lambda: interrupted)
    finally:
        # run() has already terminated owned groups before evidence can fail.
        if guard.last_command is not None:
            metadata.update(guard.last_command)
            guard.evidence(prefix.with_suffix('.command.json'), metadata)
            guard.evidence(prefix.with_suffix('.exit.txt'), str(metadata['exit']) + '\n',
                           lambda path, value: path.write_text(value))
            guard.evidence(prefix.with_suffix('.seconds.txt'), '%.6f\n' % metadata['seconds'],
                           lambda path, value: path.write_text(value))
    if guard.evidence_errors:
        raise OSError('command evidence write failed; see stderr and safety.json')
    return return_record


def checked(command, cwd, prefix, extra=None):
    record = run(command, cwd, prefix, extra)
    if record['exit']:
        raise RuntimeError('command exited %s: %s.log' % (record['exit'], prefix))
    return record


def output(command, cwd):
    # Even go env/list/version can download a toolchain or compile helpers.
    prefix = RESULT / 'queries' / ('query-%06d' % len(guard.owners))
    record = checked(command, cwd, prefix)
    return prefix.with_suffix('.log').read_text().strip()


def tree_manifest(directory):
    result = {}
    for base, dirs, files in os.walk(directory, followlinks=False):
        if Path(base) == directory:
            dirs[:] = [d for d in dirs if d != '.git']
        for name in files + [d for d in dirs if (Path(base) / d).is_symlink()]:
            path = Path(base) / name
            relative = str(path.relative_to(directory))
            result[relative] = ({'symlink': os.readlink(path)} if path.is_symlink() else
                                {'sha256': sha(path), 'mode': path.stat().st_mode & 0o777})
    return result


def snapshot(directory, baseline):
    shutil.copytree(directory, baseline, ignore=shutil.ignore_patterns('.git'), symlinks=True)
    manifest = tree_manifest(baseline)
    save(baseline.parent / (baseline.name + '-manifest.json'), manifest)
    return manifest


def restore(directory, baseline, expected, prefix):
    directory = directory.resolve()
    if directory not in owned_clones or not directory.is_relative_to(SRC.resolve()):
        raise RuntimeError('refusing restoration outside this invocation-owned clone: ' + str(directory))
    try:
        if guard.failure is None and (directory / '.git').is_dir():
            value = output(['git', 'status', '--porcelain', '--untracked-files=all', '--ignored'], directory)
            guard.evidence(str(prefix) + '-git-status.txt', value,
                           lambda path, text: path.write_text(text))
    except (Exception, SafetyAbort) as error:
        # Source repair must not depend on ps/go/git/logging still working.
        guard.evidence_errors.append({'path': str(prefix) + '-git-status.txt', 'error': str(error)})
    errors = restore_source(
        directory, baseline, expected, tree_manifest,
        lambda name, value: guard.evidence(str(prefix) + '-' + name + '.json', value))
    if errors:
        raise OSError('source restored, but restoration evidence failed: ' + '; '.join(errors))
    if guard.failure is not None:
        raise guard.failure


def clone(directory, url, revision, prefix, tag=None):
    if directory.exists():
        raise RuntimeError('refusing to reuse an existing clone: ' + str(directory))
    checked(['git', 'clone', '--quiet', '--no-checkout', url, directory], SRC, str(prefix) + '-clone')
    owned_clones.add(directory.resolve())
    ref = 'refs/tags/' + tag if tag else revision
    checked(['git', 'fetch', '--quiet', 'origin', ref], directory, str(prefix) + '-fetch')
    resolved = output(['git', 'rev-parse', 'FETCH_HEAD^{commit}'], directory)
    if resolved != revision:
        raise RuntimeError('pin mismatch: expected %s, fetched %s' % (revision, resolved))
    checked(['git', 'checkout', '--quiet', '--detach', revision], directory, str(prefix) + '-checkout')
    save(str(prefix) + '-pin.json', {'url': url, 'requested_ref': ref, 'revision': resolved})


available = []
preparation = {}
avito_disables = []


def prepare():
    global avito_disables
    checked(['go', 'build', '-o', BIN / 'benchcmp', './bench/cmd/benchcmp'], ROOT, RESULT / 'prepare/benchcmp')
    for tool in tools:
        prefix = RESULT / 'prepare' / tool
        try:
            if tool == 'gokaiju':
                checked(['go', 'build', '-o', BIN / tool, '.'], ROOT, prefix)
                pin = {'revision': output(['git', 'rev-parse', 'HEAD'], ROOT),
                       'working_tree': output(['git', 'status', '--porcelain', '--untracked-files=all'], ROOT),
                       'source': 'local working tree, including uncommitted implementation'}
            elif tool in PINS:
                url, tag, revision, package = PINS[tool]
                source = SRC / ('tool-' + tool)
                clone(source, url, revision, prefix, tag)
                checked(['go', 'build', '-o', BIN / tool, package], source, prefix)
                pin = {'url': url, 'tag': tag, 'revision': revision}
                if tool == 'avito':
                    checked([BIN / tool, '--list-mutators'], source, RESULT / 'prepare/avito-mutators')
                    catalog = (RESULT / 'prepare/avito-mutators.log').read_text().splitlines()
                    enabled = {'arithmetic/base', 'expression/comparison'}
                    if not enabled.issubset(set(catalog)):
                        raise RuntimeError('pinned Avito catalog is missing requested native mutators')
                    avito_disables = [name for name in catalog if name not in enabled]
                    save(RESULT / 'prepare/avito-operators.json', {'enabled': sorted(enabled), 'disabled_exact': avito_disables})
            else:
                source = SRC / 'ooze-harness'
                shutil.copytree(ROOT / 'bench/ooze', source)
                checked(['go', 'test', '-mod=mod', '-c', '-o', BIN / tool, '.'], source, prefix)
                module = output(['go', 'list', '-m', '-f', '{{.Version}}', 'github.com/gtramontina/ooze'], source)
                if module != OOZE_VERSION:
                    raise RuntimeError('Ooze harness resolved unpinned module: ' + module)
                pin = {'url': 'https://github.com/gtramontina/ooze', 'revision': OOZE_COMMIT,
                       'module_version': module, 'harness_manifest': tree_manifest(source)}
            pin['binary_sha256'] = sha(BIN / tool)
            pin['binary_go_version'] = output(['go', 'version', '-m', BIN / tool], ROOT)
            preparation[tool] = {'available': True, **pin}
            available.append(tool)
        except (RuntimeError, OSError) as error:
            if interrupted:
                raise
            preparation[tool] = {'available': False, 'error': str(error)}
            print('additional: %s unavailable: %s' % (tool, error), file=sys.stderr)
    save(RESULT / 'preparation.json', preparation)
    save(RESULT / 'benchcmp-binary.json', {'sha256': sha(BIN / 'benchcmp')})


def tool_command(tool, directory, pkg, dest, incremental=False, revision=None):
    extra = {}
    if tool == 'gokaiju':
        command = [BIN / tool, '--workers', WORKERS, '--timeout-coefficient', '10', '-o', dest / 'raw.json', pkg]
        raw = dest / 'raw.json'
    elif tool == 'avito':
        command = [BIN / tool, '--debug', '--exec-timeout', MUTANT_TIMEOUT]
        for name in avito_disables:
            command.extend(['--disable', name])
        command.append(pkg)
        raw = directory / 'report.json'
    elif tool == 'gomu':
        command = [BIN / tool, 'run', '--verbose', '--workers', WORKERS, '--timeout', MUTANT_TIMEOUT,
                   '--incremental=' + str(incremental).lower(), '--output=json', '--fail-on-gate=false']
        if incremental:
            command += ['--base-sha', revision]
        command.append(pkg)
        raw = directory / 'mutation-report.json'
    else:
        raw = dest / 'raw-records'
        raw.mkdir()
        extra = {'BENCH_TARGET_ROOT': str(directory), 'BENCH_TARGET_PKG': pkg,
                 'BENCHCMP_BINARY': str(BIN / 'benchcmp'), 'BENCH_OOZE_RECORDS': str(raw),
                 'BENCH_MUTANT_TIMEOUT': str(MUTANT_TIMEOUT) + 's'}
        command = [BIN / tool, '-test.run', '^TestMutation$', '-test.v', '-test.parallel', WORKERS,
                   '-test.timeout', str(OUTER_TIMEOUT) + 's']
    return command, raw, extra


def histogram(report):
    return dict(collections.Counter(m['status'] for f in report.get('files', []) or []
                                    for m in f.get('mutations', []) or []))


def configure_gomu_scope(directory, pkg, dest):
    package_dir = (directory / pkg).resolve()
    if directory.resolve() not in owned_clones or not package_dir.is_relative_to(directory.resolve()):
        raise RuntimeError('refusing Gomu configuration outside an invocation-owned clone')
    children = sorted(p.name for p in package_dir.iterdir() if p.is_dir())
    if any(name.startswith(('!', '#')) or name.strip() != name or '\n' in name or '\r' in name
           for name in children):
        raise RuntimeError('cannot represent package subdirectory literally in Gomu ignore syntax')
    # FindIgnoreFile searches from the selected directory upward. Retain the
    # exact nearest existing content, then append exclusions last so they win.
    original_path = None
    original = b''
    for parent in (package_dir, *package_dir.parents):
        candidate = parent / '.gomuignore'
        if candidate.is_file():
            original_path = candidate
            original = candidate.read_bytes()
            break
    patterns = [name + '/' for name in children]
    effective = original + (b'\n' if original and not original.endswith(b'\n') else b'')
    effective += b'# additional comparison: mutate immediate package files only\n'
    effective += ''.join(pattern + '\n' for pattern in patterns).encode()
    config = package_dir / '.gomuignore'
    if config.is_symlink():
        config.unlink()
    config.write_bytes(effective)
    (dest / 'gomu-original.gomuignore').write_bytes(original)
    (dest / 'gomu-effective.gomuignore').write_bytes(effective)
    save(dest / 'gomu-scope.json', {
        'package_directory': str(package_dir), 'config': str(config),
        'inherited_config': str(original_path) if original_path else None,
        'excluded_immediate_subdirectories': children, 'patterns_appended': patterns,
        'effective_sha256': sha(config), 'prepared_outside_native_timing': True,
        'upstream_semantics': 'parser.FindIgnoreFile; last matching directory pattern wins; directory walk prunes ignored children',
    })


def invocation(tool, directory, pkg, dest, baseline, expected, incremental=False, revision=None):
    dest.mkdir(parents=True)
    command, native, extra = tool_command(tool, directory, pkg, dest, incremental, revision)
    # Never let a seed report masquerade as this invocation's report.
    if tool in ('gomu', 'avito') and (native.exists() or native.is_symlink()):
        raise RuntimeError('native output collision in source tree: ' + str(native))
    record = None
    try:
        if tool == 'gomu':
            configure_gomu_scope(directory, pkg, dest)
        save(dest / 'source-before.json', tree_manifest(directory))
        if (directory / '.git').is_dir():
            (dest / 'worktree-before.diff').write_text(output(['git', 'diff', '--binary'], directory))
        record = run(command, directory, dest / 'native', extra)
    finally:
        # The runner has stopped owned children. Archive each available item
        # independently; a failed write must not prevent the remaining evidence
        # attempts or source restoration. Rename avoids a second raw-report copy.
        try:
            try:
                guard.evidence(dest / 'source-after.json', tree_manifest(directory))
            except Exception as error:
                guard.evidence_errors.append({'path': str(dest / 'source-after.json'), 'error': str(error)})
            if native.is_file() and native != dest / 'raw.json':
                native = archive_native(native, dest / 'raw.json')
            history = directory / '.gomu_history.json'
            if tool == 'gomu' and history.is_file():
                archive_native(history, dest / 'history-after.json')
            if guard.failure is None and (directory / '.git').is_dir():
                try:
                    value = output(['git', 'diff', '--binary'], directory)
                    guard.evidence(dest / 'worktree-after.diff', value,
                                   lambda path, text: path.write_text(text))
                except (Exception, SafetyAbort) as error:
                    guard.evidence_errors.append({'path': str(dest / 'worktree-after.diff'), 'error': str(error)})
        finally:
            restore(directory, baseline, expected, dest / 'source')
    summary = {'tool': tool, 'seconds': record['seconds'], 'exit': record['exit'],
               'conditions': record['conditions'], 'complete': record['exit'] == 0,
               'binary_sha256': preparation[tool]['binary_sha256'], 'raw_present': native.exists()}
    if native.exists():
        if tool == 'gomu':
            package_dir = (directory / pkg).resolve()
            violations = []
            for result in json.loads(native.read_text()).get('results', []) or []:
                name = (result.get('mutant') or {}).get('filePath')
                path = Path(name) if name else None
                if path is not None and not path.is_absolute():
                    path = directory / path
                if path is None or path.resolve().parent != package_dir:
                    violations.append(name or '(missing mutant.filePath)')
            summary['package_scope_violations'] = sorted(set(violations))
            if violations:
                summary['complete'] = False
                summary['comparable_mutation_work'] = False
                summary['scope_error'] = 'Gomu did not honor the immediate-package scope; results are not a valid target comparison'
        if tool == 'gokaiju':
            shutil.copy2(native, dest / 'normalized.json')
            statuses = histogram(json.loads(native.read_text()))
            meta = {'native_total': sum(statuses.values()), 'native_statuses': statuses,
                    'mapped': sum(statuses.values()), 'unmapped': 0, 'limitations': []}
            save(dest / 'meta.json', meta)
        else:
            normalized = run([BIN / 'benchcmp', 'external-normalize', '-tool', tool, '-raw', native,
                              '-dir', directory, '-pkg', pkg, '-out', dest / 'normalized.json',
                              '-meta', dest / 'meta.json', '-log', dest / 'native.log'], directory, dest / 'normalize')
            summary['normalize_exit'] = normalized['exit']
            if normalized['exit']:
                summary['complete'] = False
        if (dest / 'meta.json').is_file():
            meta = json.loads((dest / 'meta.json').read_text())
            for key in ('native_total', 'native_statuses', 'native_records', 'native_total_discrepancy',
                        'mapped', 'unmapped', 'errors', 'limitations'):
                if key in meta:
                    summary[key] = meta[key]
        if (dest / 'normalized.json').is_file():
            summary['mapped_statuses'] = histogram(json.loads((dest / 'normalized.json').read_text()))
        if summary.get('native_total', 0) == 0:
            summary['complete'] = False
            summary['comparable_mutation_work'] = False
    else:
        summary['complete'] = False
        summary['limitation'] = 'native invocation wrote no report; no cached or empty verdict report was fabricated'
        log = (dest / 'native.log').read_text(errors='replace')
        if incremental and record['exit'] == 0 and 'No files need processing - all files are up to date' in log:
            summary.update({'executed': 0, 'incremental_selection_skip': True,
                            'comparable_mutation_work': False})
    save(dest / 'summary.json', summary)
    if summary.get('package_scope_violations'):
        raise RuntimeError('Gomu ignored the package-only configuration; target blocked, see ' + str(dest / 'summary.json'))
    return summary


def compare_round(directory, pkg, result, round_number, baseline, expected):
    outcomes = []
    ref = result / ('gokaiju-run%d' % round_number) / 'normalized.json'
    if not ref.is_file():
        skipped = {'round': round_number, 'target_result': str(result), 'skipped': True, 'failed': False,
                   'reason': 'no gokaiju reference from this invocation; no unrelated reference substituted'}
        save(result / ('compare-run%d-skipped.json' % round_number), skipped)
        comparison_results.append(skipped)
        return [skipped]
    for tool in available:
        other = result / ('%s-run%d' % (tool, round_number)) / 'normalized.json'
        if tool == 'gokaiju' or not other.is_file():
            continue
        prefix = result / ('compare-%s-run%d' % (tool, round_number))
        try:
            record = run([BIN / 'benchcmp', 'compare', '-dir', directory, '-pkg', pkg,
                          '-history', RESULT / 'arbitration-history.json', '-out', str(prefix) + '-arbitration.txt',
                          '-ref', 'gokaiju=' + str(ref), '-other', tool + '=' + str(other)], directory, prefix)
        finally:
            restore(directory, baseline, expected, str(prefix) + '-source')
        log = prefix.with_suffix('.log').read_text(errors='replace')
        match = re.search(r'^verdict_mismatches:\s+(\d+)\s*$', log, re.MULTILINE)
        mismatches = int(match.group(1)) if match else None
        outcome = {'tool': tool, 'round': round_number, 'target_result': str(result), 'skipped': False,
                   'exit': record['exit'], 'verdict_mismatches': mismatches,
                   'failed': record['exit'] != 0 or mismatches is None or mismatches != 0,
                   'command_record': str(prefix.with_suffix('.command.json'))}
        save(str(prefix) + '-summary.json', outcome)
        outcomes.append(outcome)
        comparison_results.append(outcome)
    return outcomes


def warm(directory, pkg, prefix, baseline, expected):
    try:
        checked(['go', 'test', '-count=1', '-timeout', str(OUTER_TIMEOUT) + 's', pkg], directory, prefix)
    finally:
        restore(directory, baseline, expected, str(prefix) + '-source')


def measure(name, directory, pkg, result, baseline, expected, revision):
    result.mkdir(parents=True, exist_ok=True)
    save(result / 'target.json', {'name': name, 'package': pkg, 'revision': revision,
                                 'requested_workers': WORKERS, 'runs': RUNS, 'tools': available,
                                 'conditions': LIMITATIONS})
    for tool in available:
        warm(directory, pkg, result / ('warmup-' + tool), baseline, expected)
    summaries = []
    target_comparisons = []
    for number in range(1, RUNS + 1):
        order = available[(number - 1) % len(available):] + available[:(number - 1) % len(available)]
        save(result / ('order-run%d.json' % number), order)
        for tool in order:
            summaries.append(invocation(tool, directory, pkg, result / ('%s-run%d' % (tool, number)),
                                        baseline, expected))
        target_comparisons.extend(compare_round(directory, pkg, result, number, baseline, expected))
    save(result / 'summary.json', {
        'invocations': summaries, 'comparisons': target_comparisons,
        'complete': (len(available) == len(tools) and all(s.get('complete') for s in summaries)
                     and not any(c['failed'] for c in target_comparisons)),
    })
    print('\n=== %s: native, unequal workloads ===' % name, flush=True)
    print('tool       seconds  exit  native mapped unmapped   native statuses', flush=True)
    for summary in summaries:
        print('%-10s %7.3f %5s %7s %6s %8s   %s' %
              (summary['tool'], summary['seconds'], summary['exit'], summary.get('native_total', '-'),
               summary.get('mapped', '-'), summary.get('unmapped', '-'),
               json.dumps(summary.get('native_statuses', {}), sort_keys=True)), flush=True)
    print('Exact common/decided/timeout/invalid verdicts and go-test arbitration: compare-*.log; no speedup ranking.', flush=True)
    return summaries


def initial_target(name):
    url, revision, pkg = TARGETS[name]
    result = RESULT / 'initial' / name
    directory = SRC / name.replace('/', '-')
    clone(directory, url, revision, result / 'target')
    baseline = result / 'baseline-module'
    expected = snapshot(directory, baseline)
    return measure(name, directory, pkg, result, baseline, expected, revision)


def smoke():
    result = RESULT / 'smoke'
    directory = SRC / 'smoke-fixture'
    directory.mkdir()
    owned_clones.add(directory.resolve())
    (directory / 'go.mod').write_text('module example.com/additional-smoke\n\ngo 1.25.0\n')
    (directory / 'fixture.go').write_text('''package fixture

func Killed(a, b int) int { return a + b }
func Survived(a, b int) int { return a + b }
func Boundary(x int) bool { return x < 3 }
''')
    (directory / 'fixture_test.go').write_text('''package fixture

import "testing"

func TestKilled(t *testing.T) {
    if Killed(3, 2) != 5 { t.Fatal("addition changed") }
}
func TestSurvived(t *testing.T) {
    if Survived(0, 0) != 0 { t.Fatal("zero sum changed") }
}
func TestBoundary(t *testing.T) {
    if !Boundary(1) { t.Fatal("boundary changed") }
}
''')
    result.mkdir()
    baseline = result / 'baseline-module'
    expected = snapshot(directory, baseline)
    save(result / 'expected-identities.json', {
        'killed': {'file': 'fixture.go', 'line': 3, 'column': 38, 'replacement': '+ -> -'},
        'survived': {'file': 'fixture.go', 'line': 4, 'column': 40, 'replacement': '+ -> -'},
        'source': 'baseline-module/fixture.go',
        'explanation': 'Both additions execute; only the nonzero pair distinguishes addition from subtraction.',
    })
    summaries = measure('smoke', directory, '.', result, baseline, expected, 'own fixture; baseline manifest archived')
    for summary in summaries:
        statuses = summary.get('mapped_statuses', {})
        summary['smoke_killed_and_survived'] = statuses.get('KILLED', 0) > 0 and statuses.get('LIVED', 0) > 0
        summary['smoke_nonzero_mutations'] = summary.get('native_total', 0) > 0
    save(result / 'smoke-acceptance.json', {'tools': summaries, 'requested': tools,
                                         'unavailable': {t: v for t, v in preparation.items() if not v['available']},
                                         'fixture_restored': tree_manifest(directory) == expected})
    return summaries


def rerun_target(name):
    url, revision, pkg = TARGETS[name]
    result = RESULT / 'rerun' / name
    directory = SRC / name
    clone(directory, url, revision, result / 'target')
    baseline = result / 'baseline-module'
    expected = snapshot(directory, baseline)
    warm(directory, pkg, result / 'warmup', baseline, expected)
    seed = result / 'seed'
    invocation('gomu', directory, pkg, seed, baseline, expected)
    history = seed / 'history-after.json'
    if not history.is_file() or not (seed / 'raw.json').is_file():
        raise RuntimeError('Gomu seed is incomplete; cannot measure incremental reruns: ' + str(seed))
    save(result / 'history-seed.json', {'file': str(history), 'sha256': sha(history),
                                      'entries': len(json.loads(history.read_text()).get('entries', {})),
                                      'semantics': '.gomu_history.json at same absolute target path, seeded incremental=false; restored before every rerun'})
    save(result / 'limitations.json', [
        'Gomu v0.3.0 incremental selection uses git diff --name-only BASE HEAD, ignoring uncommitted worktree edits.',
        'The requested equivalent uncommitted edit is retained, not committed or bypassed to manufacture mutation work.',
        'Nochange/edit success without a native report is selection-skip, NOT cached verdict restoration or comparable mutation work.',
        'History and native reports are separate: missing incremental report is never replaced by the seed report.',
    ])
    summaries = []
    for scenario in ('nochange', 'edit'):
        if scenario == 'edit':
            file, old, new = EDITS[name]
            path = directory / file
            text = path.read_text()
            if text.count(old) != 1:
                raise RuntimeError('rerun edit does not match exactly once: ' + file)
            path.write_text(text.replace(old, new, 1))
        scenario_result = result / scenario
        scenario_result.mkdir()
        (scenario_result / 'worktree-before.diff').write_text(output(['git', 'diff', '--binary'], directory))
        scenario_baseline = scenario_result / 'expected-module'
        scenario_expected = snapshot(directory, scenario_baseline)
        warm(directory, pkg, scenario_result / 'warmup', scenario_baseline, scenario_expected)
        for number in range(1, RUNS + 1):
            shutil.copy2(history, directory / '.gomu_history.json')
            live = directory / '.gomu_history.json'
            dest = scenario_result / ('gomu-run%d' % number)
            # The seed is an input, not part of the expected source baseline;
            # restoration removes it only after the native run was archived.
            save(scenario_result / ('history-before-run%d.json' % number),
                 {'sha256': sha(live), 'matches_seed': sha(live) == sha(history), 'seed': str(history)})
            summary = invocation('gomu', directory, pkg, dest, scenario_baseline, scenario_expected,
                                 incremental=True, revision=revision)
            summary['scenario'] = scenario
            summaries.append(summary)
        restore(directory, baseline, expected, scenario_result / 'final-source')
    save(result / 'summary.json', summaries)
    return summaries


def main():
    # Refuse before even go env can download/build a pinned toolchain.
    guard.check(force_size=True)
    caller = output(['go', 'env', 'GOFLAGS'], WORK)
    ENV['GOFLAGS'] = (caller + ' ' if caller else '') + '-count=1 -p=1'
    guard.runtime_environment['GOFLAGS'] = ENV['GOFLAGS']
    save(RESULT / 'environment.json', {
        'mode': mode, 'selected_targets': selected, 'tools': tools, 'runs': RUNS,
        'requested_workers': WORKERS, 'avito_workers': 1, 'GOTOOLCHAIN': TOOLCHAIN,
        'caller_GOFLAGS': caller, 'GOFLAGS': ENV['GOFLAGS'], 'mutant_timeout_seconds': MUTANT_TIMEOUT,
        'invocation_timeout_seconds': OUTER_TIMEOUT, 'host': list(os.uname()),
        'cpu_count': os.cpu_count(), 'load_average': list(os.getloadavg()), 'limitations': LIMITATIONS,
        'go_version': output(['go', 'version'], ROOT),
        'go_environment': json.loads(output(['go', 'env', '-json', 'GOOS', 'GOARCH', 'CGO_ENABLED',
                                             'GOCACHE', 'GOMODCACHE', 'GOWORK'], ROOT)),
        'runtime_environment': {k: ENV[k] for k in ('GOMAXPROCS', 'GOMEMLIMIT', 'GOGC') if k in ENV},
        'safety_settings': SAFETY_SETTINGS,
        'isolated_runtime_environment': {k: ENV[k] for k in ('GOCACHE', 'TMPDIR', 'GOTMPDIR')},
    })
    if sys.platform == 'darwin':
        for name, command in [('power-start', ['pmset', '-g', 'batt']), ('thermal-start', ['pmset', '-g', 'therm'])]:
            run(command, ROOT, RESULT / 'conditions' / name, timeout=10)
    prepare()
    if mode == 'prepare':
        return int(len(available) != len(tools))
    if not available:
        return 1
    summaries = []
    errors = []
    if mode == 'smoke':
        summaries = smoke()
    else:
        for name in selected:
            try:
                summaries += rerun_target(name) if mode == 'rerun' else initial_target(name)
            except (RuntimeError, OSError, ValueError) as error:
                if interrupted:
                    raise
                errors.append({'target': name, 'error': str(error)})
                save(RESULT / 'target-errors.json', errors)
                print('additional: %s: %s' % (name, error), file=sys.stderr)
    comparison_failures = [entry for entry in comparison_results if entry['failed']]
    # Skip-only Gomu reruns are retained but are not comparable completed work.
    failures = any(not s.get('complete') for s in summaries) or bool(comparison_failures)
    if mode == 'smoke':
        failures |= any(not s.get('smoke_nonzero_mutations') or not s.get('smoke_killed_and_survived') for s in summaries)
    save(RESULT / 'summary.json', {'invocations': summaries, 'target_errors': errors,
                                 'comparisons': comparison_results, 'comparison_failures': comparison_failures,
                                 'unavailable': [t for t in tools if t not in available],
                                 'complete': not errors and not failures and len(available) == len(tools),
                                 'descriptive_only': True})
    return int(bool(errors) or failures or len(available) != len(tools))


status = 1
try:
    status = main()
except (SafetyAbort, RuntimeError, OSError, ValueError, InterruptedError) as error:
    # No evidence write may bypass final owned-process cleanup.
    guard.evidence(RESULT / 'error.json', {'error': str(error), 'interrupted_signal': interrupted,
                                          'safety_abort': isinstance(error, SafetyAbort)})
    print('additional: ' + str(error), file=sys.stderr)
    status = 128 + interrupted if interrupted else 1
finally:
    cleanup = guard.close()
    if guard.failure is not None or guard.evidence_errors or not cleanup['removed']:
        status = status or 1
    print('additional evidence: ' + str(RESULT), flush=True)
raise SystemExit(status)
PY
