#!/usr/bin/env python3
"""Uncached solo-profile harness. Parent owns clone, edits, warmup, and the binary.

Usage:
  python3 bench/solo-profile.py BINARY TARGET_DIR DIFF_REF PACKAGE RUNS OUTPUT_DIR

Paths are resolved before any target cwd is used. Each repeat runs modes
off, basic, events in alternating order (odd repeats forward, even reversed)
with the same binary and cwd TARGET_DIR. Inherited environment, except
GOFLAGS=-count=1, GOWORK=off, GK_SOLO_PROFILE unset for off and set to the
mode otherwise. No --cache.

Command:
  BINARY --workers 2 --timings --diff DIFF_REF -o <absolute report> PACKAGE

Artifacts under OUTPUT_DIR:
  r<N>-<mode>.json .stdout .stderr
  summary.json

stdout is one line, the same object as summary.json:
  PROFILE=<compact JSON>

Schema (summary.json and PROFILE=):
  {
    "ok": bool,
    "drift": [change, ...],          # every run's changes, each with mode and repeat
    "errors": [str, ...],            # validation and invocation failures
    "runs": [run, ...]               # execution order
  }
  run = {
    "mode": "off"|"basic"|"events",
    "repeat": int,                   # 1-based
    "exit": int|null,
    "total": number|null,            # timings aggregate total, seconds
    "solo": number|null,             # timings aggregate solo, seconds
    "count": int,                    # SOLO= rows
    "selected": int|null,            # report mutations
      "metrics_ns": {                  # sums; spawn/before/body/after are not folded in
                                       # marked: process_ns == before+body+after exactly;
                                       # spawn_ns is nested in process_ns, not added
      "work_ns": int, "acquire_ns": int, "release_ns": int,
      "spawn_ns": int, "process_ns": int, "cleanup_ns": int,
      "before_ns": int, "body_ns": int, "after_ns": int
    },
    "residual_ns": int,              # sum of work-(acquire+release+process+cleanup)
    "unmarked": int,
    "drift": [change, ...],
    "errors": [str, ...]
  }
  change = {
    "change": "added"|"removed"|"status",
    "file": str, "line": int, "column": int, "type": str,
    "status": str,                   # observed, or baseline status if removed
    "was": str                       # only for status
  }
  Top-level drift entries also have "mode" and "repeat".

Exit 0 when ok, 1 after writing the summary on drift or validation failure,
2 on usage or a non-darwin/linux host.
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
from decimal import Decimal
from pathlib import Path

MODES = ("off", "basic", "events")
METRICS = (
    "work_ns",
    "acquire_ns",
    "release_ns",
    "spawn_ns",
    "process_ns",
    "cleanup_ns",
    "before_ns",
    "body_ns",
    "after_ns",
)
TIMINGS_RE = re.compile(
    r"^timings: other=(\d+\.\d{6})s build=(\d+\.\d{6})s list=(\d+\.\d{6})s "
    r"suite=(\d+\.\d{6})s solo=(\d+\.\d{6})s mutants=(\d+\.\d{6})s total=(\d+\.\d{6})s$"
)
PHASES = ("other", "build", "list", "suite", "solo", "mutants", "total")


def order_for(repeat):
    if repeat % 2 == 1:
        return MODES
    return ("events", "basic", "off")


def zero_metrics():
    return {key: 0 for key in METRICS}


def parse_seconds(text):
    return float(Decimal(text))


def is_int(value):
    return isinstance(value, int) and not isinstance(value, bool)


def emit(summary, out_dir):
    text = json.dumps(summary, separators=(",", ":"), ensure_ascii=True)
    (out_dir / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    sys.stdout.write("PROFILE=%s\n" % text)


def load_report(path):
    data = json.loads(path.read_text())
    if not isinstance(data, dict):
        raise ValueError("report is not an object")
    files = data.get("files")
    if not isinstance(files, list):
        raise ValueError("report files is not a list")
    coords = {}
    for item in files:
        if not isinstance(item, dict):
            raise ValueError("report file entry is not an object")
        name = item.get("file_name")
        mutations = item.get("mutations")
        if not isinstance(name, str) or not isinstance(mutations, list):
            raise ValueError("report file entry missing file_name or mutations")
        for mut in mutations:
            if not isinstance(mut, dict):
                raise ValueError("mutation is not an object")
            line, column = mut.get("line"), mut.get("column")
            kind, status = mut.get("type"), mut.get("status")
            if not is_int(line) or not is_int(column) or not isinstance(kind, str) or not isinstance(status, str):
                raise ValueError("mutation coordinate or status has a bad type")
            if not kind or not status:
                raise ValueError("mutation type or status is empty")
            key = (name, line, column, kind)
            if key in coords:
                raise ValueError("duplicate coordinate %s:%s:%s %s" % key)
            coords[key] = status
    return coords


def diff_coords(base, got):
    changes = []
    for key in sorted(set(base) | set(got), key=lambda k: (k[0], k[1], k[2], k[3])):
        name, line, column, kind = key
        row = {"file": name, "line": line, "column": column, "type": kind}
        if key not in got:
            row["change"] = "removed"
            row["status"] = base[key]
        elif key not in base:
            row["change"] = "added"
            row["status"] = got[key]
        elif base[key] != got[key]:
            row["change"] = "status"
            row["was"] = base[key]
            row["status"] = got[key]
        else:
            continue
        changes.append(row)
    return changes


def parse_timings(stderr):
    found = []
    for line in stderr.splitlines():
        match = TIMINGS_RE.match(line.strip())
        if match:
            found.append(dict(zip(PHASES, (parse_seconds(v) for v in match.groups()))))
    return found


def check_solo(mode, row, index):
    errors = []
    prefix = "SOLO row %d" % index
    if not isinstance(row, dict):
        return ["%s is not an object" % prefix], None
    for key in ("pkg", "name"):
        if not isinstance(row.get(key), str):
            errors.append("%s %s is not a string" % (prefix, key))
    if not is_int(row.get("outcome")):
        errors.append("%s outcome is not an int" % prefix)
    if not isinstance(row.get("marked"), bool):
        errors.append("%s marked is not a bool" % prefix)
    if "fresh" in row and not isinstance(row.get("fresh"), bool):
        errors.append("%s fresh is not a bool" % prefix)
    values = {}
    for key in METRICS:
        value = row.get(key)
        if not is_int(value):
            errors.append("%s %s is not an int" % (prefix, key))
            continue
        if value < 0:
            errors.append("%s %s is negative" % (prefix, key))
        values[key] = value
    if len(values) != len(METRICS):
        return errors, None
    marked = row.get("marked")
    # before_ns starts before cmd.Start. spawn_ns sits inside process_ns and is not added.
    if marked is True:
        nested = values["before_ns"] + values["body_ns"] + values["after_ns"]
        if values["process_ns"] != nested:
            errors.append("%s marked process_ns is not before+body+after" % prefix)
        if values["process_ns"] < values["spawn_ns"]:
            errors.append("%s process_ns does not include spawn_ns" % prefix)
    elif marked is False:
        if values["before_ns"] or values["body_ns"] or values["after_ns"]:
            errors.append("%s unmarked event time is not zero" % prefix)
        if values["process_ns"] < values["spawn_ns"]:
            errors.append("%s process_ns does not include spawn_ns" % prefix)
    accounted = values["acquire_ns"] + values["release_ns"] + values["process_ns"] + values["cleanup_ns"]
    if values["work_ns"] < accounted:
        errors.append("%s residual is negative" % prefix)
    # outcome 0 is runner.exitedZero. A successful solo subprocess cannot report zero process time.
    if mode != "off" and row.get("outcome") == 0 and values["process_ns"] == 0:
        errors.append("%s successful solo has zero process_ns" % prefix)
    if mode == "basic" and marked is not False:
        errors.append("%s basic row is marked" % prefix)
    ident = None
    if isinstance(row.get("pkg"), str) and isinstance(row.get("name"), str):
        ident = (row["pkg"], row["name"])
    return errors, ident


def parse_solos(mode, stderr):
    rows = []
    errors = []
    idents = []
    seen = set()
    for line in stderr.splitlines():
        if not line.startswith("SOLO="):
            continue
        try:
            row = json.loads(line[5:])
        except ValueError as exc:
            errors.append("SOLO JSON: %s" % exc)
            continue
        row_errors, ident = check_solo(mode, row, len(rows) + 1)
        errors.extend(row_errors)
        rows.append(row if isinstance(row, dict) else {})
        if ident is None:
            continue
        if ident in seen:
            errors.append("duplicate solo test %s %s" % ident)
        seen.add(ident)
        idents.append(ident)
    return rows, idents, errors


def run_once(binary, target, diff, package, out_dir, repeat, mode):
    report = (out_dir / ("r%d-%s.json" % (repeat, mode))).resolve()
    stdout_path = out_dir / ("r%d-%s.stdout" % (repeat, mode))
    stderr_path = out_dir / ("r%d-%s.stderr" % (repeat, mode))
    env = os.environ.copy()
    env["GOFLAGS"] = "-count=1"
    env["GOWORK"] = "off"
    if mode == "off":
        env.pop("GK_SOLO_PROFILE", None)
    else:
        env["GK_SOLO_PROFILE"] = mode
    cmd = [
        str(binary),
        "--workers",
        "2",
        "--timings",
        "--diff",
        diff,
        "-o",
        str(report),
        package,
    ]
    record = {
        "mode": mode,
        "repeat": repeat,
        "exit": None,
        "total": None,
        "solo": None,
        "count": 0,
        "selected": None,
        "metrics_ns": zero_metrics(),
        "residual_ns": 0,
        "unmarked": 0,
        "drift": [],
        "errors": [],
    }
    try:
        proc = subprocess.run(cmd, cwd=str(target), env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    except OSError as exc:
        record["errors"].append("exec: %s" % exc)
        return record, None, None
    stdout = proc.stdout.decode("utf-8", "replace")
    stderr = proc.stderr.decode("utf-8", "replace")
    stdout_path.write_text(stdout)
    stderr_path.write_text(stderr)
    record["exit"] = proc.returncode
    if proc.returncode != 0:
        record["errors"].append("exit %d" % proc.returncode)
    if mode == "off" and "SOLO=" in stderr:
        record["errors"].append("off emitted SOLO=")
    timings = parse_timings(stderr)
    if len(timings) != 1:
        record["errors"].append("want one timings line, got %d" % len(timings))
    else:
        phases = timings[0]
        if any(phases[key] < 0 for key in PHASES):
            record["errors"].append("negative timings part")
        record["total"] = phases["total"]
        record["solo"] = phases["solo"]
    solos, idents, solo_errors = parse_solos(mode, stderr)
    record["errors"].extend(solo_errors)
    record["count"] = len(solos)
    sums = zero_metrics()
    residual = 0
    unmarked = 0
    for row in solos:
        if row.get("marked") is False:
            unmarked += 1
        accounted = 0
        complete = True
        for key in METRICS:
            value = row.get(key)
            if not is_int(value):
                complete = False
                continue
            sums[key] += value
            if key in ("acquire_ns", "release_ns", "process_ns", "cleanup_ns"):
                accounted += value
        work = row.get("work_ns")
        if complete and is_int(work):
            residual += work - accounted
    record["metrics_ns"] = sums
    record["residual_ns"] = residual
    record["unmarked"] = unmarked
    if mode == "events" and solos and unmarked == len(solos):
        record["errors"].append("events rows are all unmarked")
    coords = None
    if record["exit"] == 0:
        if report.is_file():
            try:
                coords = load_report(report)
                record["selected"] = len(coords)
            except (OSError, ValueError) as exc:
                record["errors"].append("report: %s" % exc)
        else:
            record["errors"].append("report missing")
    return record, coords, idents


def main(argv):
    if sys.platform not in ("darwin", "linux"):
        sys.stderr.write("solo-profile: darwin and linux only\n")
        return 2
    if len(argv) != 7:
        sys.stderr.write(
            "usage: python3 bench/solo-profile.py BINARY TARGET_DIR DIFF_REF PACKAGE RUNS OUTPUT_DIR\n"
        )
        return 2
    binary = Path(argv[1]).resolve()
    target = Path(argv[2]).resolve()
    diff = argv[3]
    package = argv[4]
    out_dir = Path(argv[6]).resolve()
    try:
        runs = int(argv[5])
    except ValueError:
        runs = 0
    if runs < 1 or not binary.is_file() or not target.is_dir() or diff == "" or package == "":
        sys.stderr.write("solo-profile: bad BINARY, TARGET_DIR, DIFF_REF, PACKAGE, or RUNS\n")
        return 2
    if out_dir.is_dir():
        if any(out_dir.iterdir()):
            sys.stderr.write("solo-profile: OUTPUT_DIR is not empty\n")
            return 2
    elif out_dir.exists():
        sys.stderr.write("solo-profile: OUTPUT_DIR is not a directory\n")
        return 2
    else:
        out_dir.mkdir(parents=True)

    records = []
    coords_by = []
    solos_by = []
    for repeat in range(1, runs + 1):
        for mode in order_for(repeat):
            record, coords, idents = run_once(binary, target, diff, package, out_dir, repeat, mode)
            records.append(record)
            coords_by.append(coords)
            solos_by.append(idents)

    first_off = next(record for record in records if record["mode"] == "off")
    baseline = coords_by[records.index(first_off)]
    baseline_ok = (
        first_off["exit"] == 0
        and baseline is not None
        and not any(err.startswith("report") for err in first_off["errors"])
    )
    if not baseline_ok:
        first_off["errors"].append("first off run has no coordinates")
    else:
        for record, coords in zip(records, coords_by):
            if record is first_off or coords is None:
                continue
            record["drift"] = diff_coords(baseline, coords)

    sets = []
    for record, idents in zip(records, solos_by):
        if record["mode"] == "off":
            continue
        broken = idents is None or any(
            err.startswith("SOLO") or err.startswith("duplicate solo") for err in record["errors"]
        )
        if broken:
            record["errors"].append("solo set unusable")
            sets.append(None)
            continue
        if not idents:
            record["errors"].append("empty solo set")
            sets.append(frozenset())
            continue
        sets.append(frozenset(idents))
    present = [item for item in sets if item]
    expected = present[0] if present else None
    if expected is not None:
        for record, item in zip((r for r in records if r["mode"] != "off"), sets):
            if item is not None and item != expected:
                record["errors"].append("solo set differs across basic/events")

    drift = []
    errors = []
    for record in records:
        for change in record["drift"]:
            drift.append({"mode": record["mode"], "repeat": record["repeat"], **change})
        for err in record["errors"]:
            errors.append("r%d %s: %s" % (record["repeat"], record["mode"], err))
    summary = {"ok": not drift and not errors, "drift": drift, "errors": errors, "runs": records}
    try:
        emit(summary, out_dir)
    except OSError as exc:
        sys.stderr.write("solo-profile: %s\n" % exc)
        return 1
    if errors:
        sys.stderr.write("solo-profile: %s\n" % "; ".join(errors))
    return 0 if summary["ok"] else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
