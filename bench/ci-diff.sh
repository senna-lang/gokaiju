#!/usr/bin/env bash
# Small PR CI benchmark: one killed line, gokaiju --diff HEAD vs go test.
#
#   bash bench/ci-diff.sh                  # cobra, uuid, gokaiju/report
#   bash bench/ci-diff.sh cobra|uuid|gokaiju
#   RUNS=3 WORKERS=2 bash bench/ci-diff.sh uuid
#
# Pins: bench/targets.sh. Each pin is fetched with --depth 1 (file: URI of this
# repo when the commit is already local, otherwise the pin URL). No wider
# fetch. Clones are temporary and deleted on exit. The developer checkout and
# git index are not modified. Target commands use GOWORK=off and
# TARGET_GOTOOLCHAIN. GOFLAGS is fixed to -count=1; inherited GOFLAGS and Git
# paths are ignored so the target workload stays comparable. wall_over_baseline
# is median(gokaiju)/median(baseline), not the median of per-run ratios.
# Results: bench/work/ci-diff/.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
exec python3 - "$ROOT" "$@" <<'PY'
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

# One inline comment on a line whose operators are killed in the published runs.
# --diff HEAD then selects those operators and no others.
EDITS = {
    'cobra': ('args.go', 35),
    'uuid': ('marshal.go', 19),
    'gokaiju/report': ('internal/report/report.go', 104),
}
CLI = {'cobra': 'cobra', 'uuid': 'uuid', 'gokaiju': 'gokaiju/report'}
# A one-line edit is a handful of operators. A package-sized diff is not.
SMALL_MAX = 8
COMMENT = ' // ci-diff'
PHASES = ('other', 'build', 'list', 'suite', 'solo', 'mutants', 'total')
TIMINGS_RE = re.compile(
    r'^timings: other=(\d+\.\d{6})s build=(\d+\.\d{6})s list=(\d+\.\d{6})s '
    r'suite=(\d+\.\d{6})s solo=(\d+\.\d{6})s mutants=(\d+\.\d{6})s total=(\d+\.\d{6})s$'
)
DIFF_RE = re.compile(r'^diff HEAD: (\d+) of (\d+) mutants$', re.M)


class Failure(Exception):
    pass


def log(msg):
    sys.stderr.write('[ci-diff] %s\n' % msg)


def positive_int(name, default):
    raw = os.environ.get(name, str(default))
    if not raw.isdigit() or int(raw) < 1:
        raise Failure('%s must be a positive integer, got %r' % (name, raw))
    return int(raw)


def median(values):
    xs = sorted(values)
    n = len(xs)
    if n == 0:
        raise Failure('no values to median')
    mid = n // 2
    if n % 2:
        return xs[mid]
    return (xs[mid - 1] + xs[mid]) / 2.0


def fmt(value):
    return '%.6f' % value


def git_env():
    env = os.environ.copy()
    for key in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_PREFIX'):
        env.pop(key, None)
    return env


def run(cmd, cwd=None, env=None):
    proc = subprocess.run(
        cmd, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if proc.returncode != 0:
        err = proc.stderr.decode('utf-8', 'replace').strip().splitlines()
        tail = err[-1] if err else 'exit %d' % proc.returncode
        raise Failure('%s: %s' % (cmd[0], tail))
    return proc


def git(hooks, args, cwd=None):
    return run(['git', '-c', 'core.hooksPath=%s' % hooks] + args, cwd=cwd, env=git_env())


def load_pins(root):
    text = (root / 'bench' / 'targets.sh').read_text()
    match = re.search(r'TARGETS="(.*?)"', text, re.S)
    if not match:
        raise Failure('bench/targets.sh has no TARGETS list')
    pins = {}
    for line in match.group(1).splitlines():
        line = line.strip()
        if not line:
            continue
        parts = line.split('|')
        if len(parts) != 4:
            raise Failure('bad pin line in bench/targets.sh: %s' % line)
        name, url, commit, pkg = parts
        pins[name] = {'url': url, 'commit': commit, 'package': pkg}
    for name in EDITS:
        if name not in pins:
            raise Failure('pin %s missing from bench/targets.sh' % name)
    return pins


def have_commit(root, commit):
    proc = subprocess.run(
        ['git', '-C', str(root), 'cat-file', '-e', commit + '^{commit}'],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=git_env())
    return proc.returncode == 0


def pin_source(root, url, commit):
    # Same depth-1 fetch either way. file: only when the pin object is already
    # here; otherwise the pin URL. The pin is not fetched again without --depth.
    if have_commit(root, commit):
        return Path(root).resolve().as_uri()
    return url


def clone_pin(dest, url, commit, root, hooks):
    root_s = str(root.resolve())
    dest_s = str(dest.resolve()) if dest.exists() else str(dest.parent.resolve() / dest.name)
    if dest_s == root_s or dest_s.startswith(root_s + os.sep):
        raise Failure('refusing to clone inside the developer checkout')
    dest.parent.mkdir(parents=True, exist_ok=True)
    source = pin_source(root, url, commit)
    log('fetching %s --depth 1 %s' % (source, commit[:12]))
    git(hooks, ['init', '-q', str(dest)])
    git(hooks, ['-C', str(dest), 'remote', 'add', 'origin', source])
    git(hooks, ['-C', str(dest), 'fetch', '--quiet', '--depth', '1', 'origin', commit])
    git(hooks, ['-C', str(dest), 'checkout', '--quiet', '--detach', 'FETCH_HEAD'])
    head = git(hooks, ['-C', str(dest), 'rev-parse', 'HEAD']).stdout.decode().strip()
    if head != commit:
        raise Failure('clone HEAD %s, want %s' % (head, commit))


def apply_comment(dest, rel, line_no):
    path = (dest / rel).resolve()
    root = dest.resolve()
    if path != root and root not in path.parents:
        raise Failure('edit escaped the clone: %s' % rel)
    if not path.is_file():
        raise Failure('missing %s in clone' % rel)
    lines = path.read_bytes().splitlines(keepends=True)
    if line_no < 1 or line_no > len(lines):
        raise Failure('%s has no line %d' % (rel, line_no))
    line = lines[line_no - 1]
    ending = b''
    body = line
    if line.endswith(b'\r\n'):
        ending, body = b'\r\n', line[:-2]
    elif line.endswith(b'\n'):
        ending, body = b'\n', line[:-1]
    text = body.decode('utf-8')
    if not text.strip():
        raise Failure('%s:%d is blank' % (rel, line_no))
    if text.endswith(COMMENT):
        raise Failure('%s:%d already has the ci-diff comment' % (rel, line_no))
    lines[line_no - 1] = (text + COMMENT).encode('utf-8') + ending
    path.write_bytes(b''.join(lines))


def worktree_dirty(dest, hooks, rel):
    names = git(hooks, ['-C', str(dest), 'diff', '--name-only', 'HEAD']).stdout.decode().split()
    others = git(
        hooks, ['-C', str(dest), 'ls-files', '--others', '--exclude-standard', '-z']
    ).stdout.split(b'\0')
    others = [name.decode() for name in others if name]
    if names != [rel] or others:
        raise Failure('worktree is not the one-line edit %s (changed %s, untracked %s)' % (rel, names, others))


def target_toolchain():
    return os.environ.get('TARGET_GOTOOLCHAIN', 'go1.25.7')


def target_env():
    # Fixed flags, not the caller's. git_env drops GIT_DIR and the other Git
    # path variables so --diff and go test see the clone, not the developer shell.
    env = git_env()
    env['GOTOOLCHAIN'] = target_toolchain()
    env['GOWORK'] = 'off'
    env['GOFLAGS'] = '-count=1'
    return env


def timed(cmd, cwd, env):
    start = time.monotonic()
    proc = subprocess.run(cmd, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    return time.monotonic() - start, proc


def parse_timings(stderr):
    found = []
    for line in stderr.decode('utf-8', 'replace').splitlines():
        match = TIMINGS_RE.match(line.strip())
        if match:
            found.append(dict(zip(PHASES, (float(v) for v in match.groups()))))
    if len(found) != 1:
        raise Failure('want one timings line on stderr, got %d' % len(found))
    return found[0]


def parse_diff(stdout):
    found = DIFF_RE.findall(stdout.decode('utf-8', 'replace'))
    if len(found) != 1:
        raise Failure('want one diff HEAD line, got %d' % len(found))
    return int(found[0][0]), int(found[0][1])


def coordinates(report_path):
    try:
        data = json.loads(report_path.read_text())
    except (OSError, ValueError) as exc:
        raise Failure('report: %s' % exc)
    elapsed = data.get('elapsed_time')
    if isinstance(elapsed, bool) or not isinstance(elapsed, (int, float)):
        raise Failure('report elapsed_time missing or not a number')
    coords = {}
    for item in data.get('files') or []:
        name = item.get('file_name')
        for mut in item.get('mutations') or []:
            key = (name, mut.get('line'), mut.get('column'), mut.get('type'))
            if key in coords:
                raise Failure('duplicate coordinate %s' % (key,))
            status = mut.get('status')
            if not status:
                raise Failure('missing status at %s' % (key,))
            coords[key] = status
    return coords, float(elapsed)


def check_timings(timings, elapsed):
    total = timings['total']
    # Printed seconds are rounded to 1e-6. One microsecond covers total vs
    # elapsed_time; four covers the six phase values summing back to total.
    if abs(total - elapsed) > 1e-6:
        raise Failure('timings total %.6f, elapsed_time %.6f' % (total, elapsed))
    parts = (timings['other'] + timings['build'] + timings['list'] + timings['suite']
             + timings['solo'] + timings['mutants'])
    if abs(parts - total) > 4e-6:
        raise Failure('timings phases sum %.6f, total %.6f' % (parts, total))


def check_selection(coords, rel, line_no, announced):
    n = len(coords)
    if announced != n:
        raise Failure('diff line says %d mutants, report has %d' % (announced, n))
    if n == 0:
        raise Failure('empty selection')
    if n > SMALL_MAX:
        raise Failure('non-small selection: %d mutants (max %d)' % (n, SMALL_MAX))
    off = ['%s:%s:%s %s' % key for key in sorted(coords, key=lambda k: (str(k[0]), k[1] or 0, k[2] or 0, str(k[3])))
           if key[0] != rel or key[1] != line_no]
    if off:
        raise Failure('selection not confined to %s:%d: %s' % (rel, line_no, ', '.join(off)))


def coord_text(key):
    name, line, column, kind = key
    return '%s:%s:%s %s' % (name, line, column, kind)


def write_summary(path, payload):
    lines = [
        'invocation: %s' % payload['invocation'],
        'runs: %d' % payload['runs'],
        'workers: %d' % payload['workers'],
        'small_max: %d' % SMALL_MAX,
        'toolchain: %s' % payload['toolchain'],
        'build_s: %s (excluded)' % fmt(payload['build_s']),
        'status: %s' % payload['status'],
        'results: %s' % payload['results'],
        '',
    ]
    for target in payload['targets']:
        if 'commit' not in target:
            lines.append('target %s' % target.get('cli', '?'))
            if target.get('error'):
                lines.append('  error: %s' % target['error'])
            lines.append('')
            continue
        lines.append('target %s pin=%s pkg=%s edit=%s:%d' % (
            target['cli'], target['commit'], target['package'], target['edit_file'], target['edit_line']))
        if target.get('warmup_s') is not None:
            lines.append('  warmup_s: %s (excluded)' % fmt(target['warmup_s']))
        selected = target.get('selected')
        found = target.get('found')
        if selected is not None:
            lines.append('  selected: %s of %s' % (selected, found))
        for key in target.get('coordinates') or []:
            lines.append('  mutant: %s' % key)
        for label in ('baseline_wall_s', 'gokaiju_wall_s'):
            values = target.get(label) or []
            if values:
                lines.append('  %s: %s median=%s' % (
                    label, ' '.join(fmt(v) for v in values), fmt(median(values))))
        if target.get('wall_over_baseline') is not None:
            lines.append('  wall_over_baseline: %s' % fmt(target['wall_over_baseline']))
        timings = target.get('timings') or {}
        for phase in PHASES:
            values = timings.get(phase) or []
            if values:
                lines.append('  timings_%s_s: %s median=%s' % (
                    phase, ' '.join(fmt(v) for v in values), fmt(median(values))))
        drift = target.get('drift') or []
        if target.get('completed') and not drift:
            lines.append('  drift: none')
        for item in drift:
            lines.append('  drift: %s %s' % (item['coordinate'], ' '.join(
                'run%d=%s' % (i + 1, status) for i, status in enumerate(item['statuses']))))
        if target.get('error'):
            lines.append('  error: %s' % target['error'])
        lines.append('')
    text = '\n'.join(lines).rstrip() + '\n'
    path.write_text(text)
    return text


def measure(spec, ctx):
    cli = spec['cli']
    pin = spec['pin']
    rel, line_no = spec['edit']
    dest = ctx['tmp'] / cli
    out = ctx['out'] / cli
    out.mkdir(parents=True)
    record = {
        'cli': cli,
        'name': spec['name'],
        'commit': pin['commit'],
        'package': pin['package'],
        'edit_file': rel,
        'edit_line': line_no,
        'completed': False,
        'baseline_wall_s': [],
        'gokaiju_wall_s': [],
        'timings': {phase: [] for phase in PHASES},
        'drift': [],
    }
    try:
        clone_pin(dest, pin['url'], pin['commit'], ctx['root'], ctx['hooks'])
        apply_comment(dest, rel, line_no)
        worktree_dirty(dest, ctx['hooks'], rel)
        log('%s warmup go test (excluded)' % cli)
        warm_elapsed, warm = timed(
            ['go', 'test', '-count=1', pin['package']], dest, ctx['env'])
        (out / 'warmup.log').write_bytes(warm.stdout + warm.stderr)
        if warm.returncode != 0:
            raise Failure('warmup go test failed (exit %d)' % warm.returncode)
        record['warmup_s'] = warm_elapsed
        per_run = []
        for run_i in range(1, ctx['runs'] + 1):
            git(ctx['hooks'], ['-C', str(dest), 'checkout', '--quiet', '--', '.'])
            git(ctx['hooks'], ['-C', str(dest), 'clean', '-fdq'])
            apply_comment(dest, rel, line_no)
            worktree_dirty(dest, ctx['hooks'], rel)
            log('%s run %d/%d baseline' % (cli, run_i, ctx['runs']))
            base_s, base = timed(['go', 'test', '-count=1', pin['package']], dest, ctx['env'])
            (out / ('baseline-run%d.log' % run_i)).write_bytes(base.stdout + base.stderr)
            if base.returncode != 0:
                raise Failure('baseline go test failed (exit %d)' % base.returncode)
            report = out / ('gokaiju-run%d.json' % run_i)
            log('%s run %d/%d gokaiju --diff HEAD' % (cli, run_i, ctx['runs']))
            cmd = [
                str(ctx['bin']), '--timings', '--diff', 'HEAD', '--workers', str(ctx['workers']),
                '-o', str(report), pin['package'],
            ]
            wall_s, proc = timed(cmd, dest, ctx['env'])
            (out / ('gokaiju-run%d.stdout' % run_i)).write_bytes(proc.stdout)
            (out / ('gokaiju-run%d.stderr' % run_i)).write_bytes(proc.stderr)
            if proc.returncode != 0:
                raise Failure('gokaiju failed (exit %d)' % proc.returncode)
            chosen, found = parse_diff(proc.stdout)
            timings = parse_timings(proc.stderr)
            coords, elapsed = coordinates(report)
            check_timings(timings, elapsed)
            check_selection(coords, rel, line_no, chosen)
            record['baseline_wall_s'].append(base_s)
            record['gokaiju_wall_s'].append(wall_s)
            for phase in PHASES:
                record['timings'][phase].append(timings[phase])
            record['selected'] = chosen
            record['found'] = found
            per_run.append(coords)
        keys = set()
        for coords in per_run:
            keys.update(coords)
        record['coordinates'] = [coord_text(key) for key in sorted(keys, key=lambda k: (str(k[0]), k[1] or 0, k[2] or 0, str(k[3])))]
        drift = []
        for key in sorted(keys, key=lambda k: (str(k[0]), k[1] or 0, k[2] or 0, str(k[3]))):
            statuses = [coords.get(key, 'MISSING') for coords in per_run]
            if len(set(statuses)) > 1:
                drift.append({'coordinate': coord_text(key), 'statuses': statuses})
        record['drift'] = drift
        base = median(record['baseline_wall_s'])
        # Ratio of medians, not the median of per-run ratios.
        record['wall_over_baseline'] = (median(record['gokaiju_wall_s']) / base) if base else None
        record['completed'] = True
        if drift:
            shown = '; '.join('%s %s' % (item['coordinate'], ','.join(item['statuses'])) for item in drift)
            raise Failure('verdict drift: %s' % shown)
    except Failure as exc:
        record['error'] = str(exc)
        log('FAIL %s: %s' % (cli, exc))
    return record


def usage():
    return (
        'usage: bash bench/ci-diff.sh [cobra|uuid|gokaiju]\n'
        'Target commands use GOWORK=off and TARGET_GOTOOLCHAIN (default go1.25.7).\n'
        'Target GOFLAGS is fixed to -count=1. Inherited GOFLAGS and Git paths are\n'
        'intentionally ignored. Pins are fetched with --depth 1 only\n'
        '(file: URI when the commit is already local, otherwise the pin URL).\n'
        'wall_over_baseline is median(gokaiju wall) / median(baseline wall).\n'
    )


def main(argv):
    if any(arg in ('-h', '--help') for arg in argv[2:]):
        sys.stderr.write(usage())
        return 2
    if len(argv) > 3:
        sys.stderr.write(usage())
        return 2
    choice = argv[2] if len(argv) == 3 else ''
    if choice and choice not in CLI:
        sys.stderr.write(usage())
        return 2
    root = Path(argv[1]).resolve()
    try:
        runs = positive_int('RUNS', 3)
        workers = positive_int('WORKERS', 2)
        pins = load_pins(root)
    except Failure as exc:
        log('error: %s' % exc)
        return 1
    names = [CLI[choice]] if choice else [CLI[name] for name in ('cobra', 'uuid', 'gokaiju')]
    stamp = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime()) + '-' + os.urandom(3).hex()
    out = root / 'bench' / 'work' / 'ci-diff' / stamp
    out.mkdir(parents=True)
    tmp = Path(tempfile.mkdtemp(prefix='gokaiju-ci-diff-', dir='/tmp'))
    hooks = tmp / 'hooks'
    hooks.mkdir()
    src = tmp / 'src'
    src.mkdir()
    build_s = 0.0
    status = 'fail'
    targets = []
    try:
        bin_path = tmp / 'bin' / 'gokaiju'
        bin_path.parent.mkdir()
        log('building gokaiju (excluded)')
        build_env = os.environ.copy()
        build_env.pop('GOTOOLCHAIN', None)
        started = time.monotonic()
        built = subprocess.run(
            ['go', 'build', '-o', str(bin_path), '.'], cwd=str(root), env=build_env,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        build_s = time.monotonic() - started
        (out / 'gokaiju-build.log').write_bytes(built.stdout + built.stderr)
        if built.returncode != 0:
            raise Failure('go build failed')
        digest = hashlib.sha256(bin_path.read_bytes()).hexdigest()
        env = target_env()
        (out / 'env.txt').write_text(
            'invocation: bash bench/ci-diff.sh%s\nruns: %d\nworkers: %d\n'
            'TARGET_GOTOOLCHAIN: %s\nGOWORK: %s\nGOFLAGS: %s\n'
            'gokaiju_sha256: %s\nsmall_max: %d\n' % (
                (' ' + choice) if choice else '', runs, workers, env['GOTOOLCHAIN'],
                env['GOWORK'], env['GOFLAGS'], digest, SMALL_MAX))
        ctx = {
            'root': root, 'tmp': src, 'out': out, 'hooks': hooks, 'bin': bin_path,
            'runs': runs, 'workers': workers, 'env': env,
        }
        for name in names:
            targets.append(measure({
                'cli': 'gokaiju' if name == 'gokaiju/report' else name,
                'name': name,
                'pin': pins[name],
                'edit': EDITS[name],
            }, ctx))
        status = 'ok' if all(item.get('completed') and not item.get('error') for item in targets) else 'fail'
    except Failure as exc:
        log('error: %s' % exc)
        if not targets:
            targets.append({'cli': '-', 'error': str(exc), 'completed': False})
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    payload = {
        'invocation': 'bash bench/ci-diff.sh' + ((' ' + choice) if choice else ''),
        'runs': runs,
        'workers': workers,
        'toolchain': target_toolchain(),
        'build_s': build_s,
        'status': status,
        'results': str(out),
        'targets': targets,
    }
    text = write_summary(out / 'summary.txt', payload)
    (out / 'summary.json').write_text(json.dumps(payload, indent=2, sort_keys=True) + '\n')
    sys.stdout.write(text)
    log('results: %s' % out)
    return 0 if status == 'ok' else 1


if __name__ == '__main__':
    try:
        sys.exit(main(sys.argv))
    except Failure as exc:
        log('error: %s' % exc)
        sys.exit(1)
PY
