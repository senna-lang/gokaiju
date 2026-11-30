"""Read-only process-table trace for cache_pair safety attribution.

Each safety sample adds one bounded ps snapshot to a gzip JSONL trace. This
observes and attributes processes only; it never signals, reaps, or controls
them. Tasks that start and exit between samples are not captured, and a
process reparented away from the runner (for example after its parent exits)
is no longer attributed to it.
"""

import gzip
import json
import math
import os
from pathlib import Path
import re
import subprocess

from additional_safety import Sensors

PS = '/bin/ps'
PS_FIELDS = 'pid=,ppid=,pgid=,lstart=,time=,pcpu=,rss=,state=,ucomm='
PS_ENV = {'LC_ALL': 'C', 'PATH': '/usr/bin:/bin'}
PS_TIMEOUT_SECONDS = 2
DEFAULT_MAX_BYTES = 192 * 1024 ** 2

ROW = re.compile(
    r'\s*(\d+)\s+(\d+)\s+(\d+)\s+'
    r'(\w{3}\s+\w{3}\s+\d+\s+\d+:\d+:\d+\s+\d{4}|-)\s+'
    r'((?:\d+-)?(?:\d+:)?\d+:\d+(?:\.\d+)?|-)\s+'
    r'(\d+(?:\.\d+)?|-)\s+(\d+|-)\s+(\S+)\s*(.*)')
CPU_TIME = re.compile(r'(?:(\d+)-)?(?:(\d+):)?(\d+):(\d+(?:\.\d+)?)')


def _cpu_seconds(text):
    # Darwin prints mm:ss.hh with unbounded minutes; Linux may add hours and days.
    if text == '-':
        return None
    match = CPU_TIME.fullmatch(text)
    if match is None:
        raise RuntimeError('unparseable process CPU time')
    days, hours, minutes, seconds = match.groups()
    return int(days or 0) * 86400 + int(hours or 0) * 3600 + int(minutes) * 60 + float(seconds)


def _name(text):
    base = os.path.basename(text)[:64]
    safe = ''.join(char if char.isprintable() else '?' for char in base)
    return safe or None


def _owned(rows, runner):
    # A process is owned when its PPID chain reaches the runner; cycles and unknown ancestors are not owned.
    parent = {row['pid']: row['ppid'] for row in rows}
    verdict = {runner: True}
    for pid in parent:
        chain = []
        current = pid
        while current not in verdict and current in parent and current not in chain:
            chain.append(current)
            current = parent[current]
        result = verdict.get(current, False)
        for node in chain:
            verdict[node] = result
    return verdict


def _parse_table(text, runner, observer):
    rows = []
    for number, line in enumerate(text.splitlines(), 1):
        match = ROW.fullmatch(line)
        if match is None:
            raise RuntimeError('unparseable process table line ' + str(number))
        pid, ppid, pgid, birth, cpu, pcpu, rss, state, name = match.groups()
        rows.append({
            'pid': int(pid), 'ppid': int(ppid), 'pgid': int(pgid),
            'birth': None if birth == '-' else ' '.join(birth.split()),
            'state': None if state == '-' else state,
            'name': None if name.strip() in ('', '-') else _name(name.strip()),
            'rss_kib': None if rss == '-' else int(rss),
            'ps_cpu_pct': None if pcpu == '-' else float(pcpu),
            'cpu_seconds': _cpu_seconds(cpu),
        })
    pids = [row['pid'] for row in rows]
    if not rows:
        raise RuntimeError('empty process table')
    if len(set(pids)) != len(pids):
        raise RuntimeError('duplicate process identifiers in process table')
    if runner not in pids:
        raise RuntimeError('runner absent from process table')
    for row in rows:
        cpu = row['ps_cpu_pct']
        if cpu is not None and not math.isfinite(cpu):
            raise RuntimeError('nonfinite process CPU reading')
        if cpu is None and not _zombie(row['state']):
            raise RuntimeError('missing process CPU reading for a live process')
    owned = _owned(rows, runner)
    for row in rows:
        row['owned'] = owned[row['pid']]
        row['observer'] = row['pid'] == observer
    return rows


def _zombie(state):
    return state is not None and state.startswith('Z')


def _cores(rows, owned):
    # ps %CPU is per core; sum only the rows in this owned class and convert to cores.
    # Zombies may lack a reading (they hold no CPU); live rows were validated in _parse_table.
    total = 0.0
    for row in rows:
        if row['owned'] != owned or row['ps_cpu_pct'] is None:
            continue
        total += row['ps_cpu_pct']
    return total / 100


class ProcessSensors(Sensors):
    def __init__(self, output_file, *, max_bytes=DEFAULT_MAX_BYTES):
        self._label = None
        self._max_bytes = max_bytes
        # O_EXCL refuses to reuse a trace; 0600 because process names are sensitive.
        self._raw = os.fdopen(os.open(Path(output_file), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'wb')
        # An empty filename keeps the original path out of the gzip header.
        self._gzip = gzip.GzipFile(filename='', fileobj=self._raw, mode='wb', compresslevel=1)

    @property
    def label(self):
        return self._label

    @label.setter
    def label(self, value):
        if value is not None and not isinstance(value, str):
            raise TypeError('label must be a string or None')
        self._label = value

    def sample(self, paths):
        sample = super().sample(paths)
        runner = os.getpid()
        processes = self._process_table(runner)
        external_cpu = _cores(processes, owned=False)
        owned_cpu = _cores(processes, owned=True)
        row = {'runner_pid': runner, 'unix': sample['unix'], 'monotonic': sample['monotonic'],
               'load1': sample['load1'], 'label': self._label,
               'external_cpu_cores': external_cpu, 'owned_cpu_cores': owned_cpu,
               'processes': processes}
        self._append(row)
        result = dict(sample)
        result['external_cpu_cores'] = external_cpu
        result['owned_cpu_cores'] = owned_cpu
        return result

    def close(self):
        if self._gzip is None:
            return
        gz, raw = self._gzip, self._raw
        self._gzip = None
        try:
            gz.close()
        finally:
            raw.close()

    def _append(self, row):
        if self._gzip is None:
            raise RuntimeError('process trace is closed')
        if self._raw.tell() >= self._max_bytes:
            raise RuntimeError('process trace reached its output cap')
        self._gzip.write((json.dumps(row, separators=(',', ':'), allow_nan=False) + '\n').encode('utf-8'))
        self._gzip.flush()  # Sync-flush each row so the stream is readable while running.

    @staticmethod
    def _process_table(runner):
        try:
            proc = subprocess.Popen([PS, '-Aww', '-o', PS_FIELDS], stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                    env=PS_ENV, text=True, encoding='utf-8', errors='replace')
        except OSError as error:
            raise RuntimeError('process table sensor failed to start: ' + error.strerror) from None
        try:
            stdout, _ = proc.communicate(timeout=PS_TIMEOUT_SECONDS)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.communicate()
            raise RuntimeError('process table sampling timed out') from None
        if proc.returncode:
            raise RuntimeError('process table sampling failed with status ' + str(proc.returncode))
        return _parse_table(stdout, runner, proc.pid)
