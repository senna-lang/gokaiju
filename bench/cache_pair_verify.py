#!/usr/bin/env python3
"""Independent verifier for the gokaiju/gomutants result-cache pair benchmark.

Usage: python3 bench/cache_pair_verify.py OUTPUT_DIR

Reads only the artifacts that bench/cache_pair.py wrote under OUTPUT_DIR and
writes OUTPUT_DIR/summary.json. It runs and measures nothing.

Artifact contract:
  environment.json   commit (the pin), edit (names s1/angle.go, the old text
                     "if val < 0 {" and the new text "if 0 > val {"),
                     packages (./r1 and ./s1, or bare), workers (1), tools.<name>.sha256
                     and the gomutants module version from tools.gomutants.go_version_m (v0.7.3), go_version.
  safety.json        cleanup (or runtime_cleanup / guard_cleanup) with
                     removed true, remaining_owned_processes [], and
                     process_cleanup_errors [] when present.
  sleep.json         checked true and events [] (no sleep/DarkWake in the
                     measurement interval).
  <scenario>/<tool>/<trial>.json       native report (gremlins-compatible JSON)
  <scenario>/<tool>/<trial>.log        native stdout and stderr
  <scenario>/<tool>/<trial>.meta.json  seconds (native invocation only), exit,
                     argv (list of strings), seed_sha256 (null for off, 64 hex
                     for seed and runN), and guard or reference (at least one).
  Scenarios: nochange (off, seed, run1-3) and edit (off, run1-3). Both tools
  always inspect r1 and s1 in one invocation. The edit changes s1/angle.go only.

Gokaiju cache output (stdout, cache runs only):
  cache: N hit packages, M reused mutants
  cache <import path>: hit|miss|bypass[ (reason)]
gomutants: the report's mutants_cached total. It does not emit per-mutant
misses, so per-mutant misses are recorded as not emitted.

Checks: the cached report of every trial is compared with the uncached off
report of the same scenario (identity file, line, column, type and status;
go_module; exit code; no duplicate identities; both packages present and
nonempty; no infrastructure errors). Argv must match the runner's shape: the
target pair last, one worker, the trial's cache switch, and no diff flag. Each
guard record must prove a valid speed claim, with no abort, no remaining
owned process and no cleanup error. The seed archive SHA256 is computed from the
saved file and must equal the recorded seed_sha256; each restored cache digest
must equal it. Every mutant status must be KILLED, LIVED, NOT COVERED, TIMED OUT
or NOT VIABLE. Nochange measured runs: each package is hit or bypass, with the
per-package reason recorded, and at least one package is hit. Edit runs: r1 must
hit and the edited s1 must be a miss or a bypass. Both tools must exit 0. The
safety record (descendants proven gone, empty evidence_errors) and sleep record
must be clean.

Exit status: 0 accepted; 1 rejected (summary.json still lists every reason and
the raw rows, and timings are withheld); 2 bad command line.
"""

from __future__ import annotations

import hashlib
import json
import math
import posixpath
import re
import statistics
import sys
from pathlib import Path

PIN_COMMIT = "5e8d6967632ac525710fe8003a87ca2614bca61e"
PACKAGES = ("r1", "s1")
EDITED_PACKAGE = "s1"
EDIT_FILE = "s1/angle.go"
EDIT_OLD = "if val < 0 {"
EDIT_NEW = "if 0 > val {"
TOOLS = ("gokaiju", "gomutants")
SCENARIOS = ("nochange", "edit")
SCENARIO_TRIALS = {
    "nochange": ("off", "seed", "run1", "run2", "run3"),
    "edit": ("off", "run1", "run2", "run3"),
}
MEASURED = ("run1", "run2", "run3")
GOMUTANTS_VERSION = "v0.7.3"
# The runner raises on any nonzero exit, so only exit 0 is a completed invocation.
EXIT_SUCCESS = {"gokaiju": {0}, "gomutants": {0}}
# Mutant statuses from gokaiju and gomutants v0.7.3. Any other value is rejected.
STATUSES = frozenset({"KILLED", "LIVED", "NOT COVERED", "TIMED OUT", "NOT VIABLE"})
COUNT_KEYS = (
    "mutants_total",
    "mutants_killed",
    "mutants_lived",
    "mutants_not_viable",
    "mutants_not_covered",
    "mutants_timed_out",
    "mutants_infra_error",
    "mutants_cached",
)
EMPTY_SHA256 = hashlib.sha256(b"").hexdigest()
SHA256_RE = re.compile(r"[0-9a-f]{64}")
CACHE_SUMMARY_RE = re.compile(r"^cache: (\d+) hit packages, (\d+) reused mutants$", re.MULTILINE)
CACHE_PACKAGE_RE = re.compile(r"^cache (\S+): (hit|miss|bypass)(?: \((.+)\))?$", re.MULTILINE)
GOKAIJU_ERROR_RE = re.compile(r"^gokaiju: .*$", re.MULTILINE)


def is_int(value):
    return isinstance(value, int) and not isinstance(value, bool)


def is_number(value):
    return isinstance(value, (int, float)) and not isinstance(value, bool)


def valid_sha(value):
    return isinstance(value, str) and SHA256_RE.fullmatch(value) is not None


def read_json(path, label, errors):
    if not path.is_file():
        errors.append(f"{label}: missing {path.name}")
        return None
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: unreadable {path.name}: {exc}")
        return None


def read_text(path, label, errors):
    if not path.is_file():
        errors.append(f"{label}: missing {path.name}")
        return None
    try:
        return path.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        errors.append(f"{label}: unreadable {path.name}: {exc}")
        return None


def tool_version(entry):
    """Return a tool's version: an explicit field, or the module version from `go version -m` text."""
    if isinstance(entry.get("version"), str):
        return entry["version"]
    text = entry.get("go_version_m")
    if isinstance(text, str):
        match = re.search(r"^\s*mod\s+github\.com/gomutants/gomutants\s+(\S+)", text, re.M)
        if match:
            return match.group(1)
    return None


def check_environment(out, errors):
    label = "environment.json"
    env = read_json(out / "environment.json", label, errors)
    if not isinstance(env, dict):
        return None
    if env.get("commit") != PIN_COMMIT:
        errors.append(f"{label}: commit {env.get('commit')!r} is not the pin {PIN_COMMIT}")
    if env.get("workers") != 1 or not is_int(env.get("workers")):
        errors.append(f"{label}: workers must be 1, got {env.get('workers')!r}")
    packages = env.get("packages")
    names = [p[2:] if isinstance(p, str) and p.startswith("./") else p for p in packages] if isinstance(packages, list) else None
    if names is None or sorted(names) != sorted(PACKAGES):
        errors.append(f"{label}: packages must be {list(PACKAGES)} (optional ./ prefix), got {packages!r}")
    edit_text = json.dumps(env.get("edit"), sort_keys=True, ensure_ascii=False)
    for needle in (EDIT_FILE, EDIT_OLD, EDIT_NEW):
        if needle not in edit_text:
            errors.append(f"{label}: edit record does not contain {needle!r}")
    tools = env.get("tools")
    if not isinstance(tools, dict):
        errors.append(f"{label}: tools must be an object")
        tools = {}
    summary_tools = {}
    for tool in TOOLS:
        entry = tools.get(tool)
        if not isinstance(entry, dict):
            errors.append(f"{label}: tools.{tool} missing")
            entry = {}
        if not valid_sha(entry.get("sha256")):
            errors.append(f"{label}: tools.{tool}.sha256 must be 64 lowercase hex")
        summary_tools[tool] = {"sha256": entry.get("sha256"), "version": tool_version(entry)}
    gomutants = tools.get("gomutants")
    if isinstance(gomutants, dict) and tool_version(gomutants) != GOMUTANTS_VERSION:
        errors.append(f"{label}: tools.gomutants must be {GOMUTANTS_VERSION}, got {tool_version(gomutants)!r}")
    if not isinstance(env.get("go_version"), str) or not env["go_version"]:
        errors.append(f"{label}: go_version missing")
    return {
        "commit": env.get("commit"),
        "edit": env.get("edit"),
        "packages": packages,
        "workers": env.get("workers"),
        "go_version": env.get("go_version"),
        "tools": summary_tools,
    }


def check_safety(out, errors):
    label = "safety.json"
    data = read_json(out / "safety.json", label, errors)
    if not isinstance(data, dict):
        return None
    key = next((k for k in ("cleanup", "runtime_cleanup", "guard_cleanup") if isinstance(data.get(k), dict)), None)
    if key is None:
        errors.append(f"{label}: no cleanup object (cleanup, runtime_cleanup or guard_cleanup)")
        return None
    cleanup = data[key]
    if cleanup.get("removed") is not True:
        errors.append(f"{label}: {key}.removed must be true")
    if cleanup.get("remaining_owned_processes") != []:
        errors.append(f"{label}: {key}.remaining_owned_processes must be []")
    if "process_cleanup_errors" in cleanup and cleanup["process_cleanup_errors"] != []:
        errors.append(f"{label}: {key}.process_cleanup_errors must be []")
    if data.get("failure") not in (None, "", []):
        errors.append(f"{label}: failure recorded: {data.get('failure')!r}")
    if cleanup.get("descendants_proven_gone") is not True:
        errors.append(f"{label}: {key}.descendants_proven_gone must be true")
    if cleanup.get("error") not in (None, ""):
        errors.append(f"{label}: {key}.error: {cleanup.get('error')!r}")
    if data.get("evidence_errors") != []:
        errors.append(f"{label}: evidence_errors must be [] (got {data.get('evidence_errors')!r})")
    return {"cleanup_key": key, "removed": cleanup.get("removed"),
            "remaining_owned_processes": cleanup.get("remaining_owned_processes")}


def check_sleep(out, errors):
    label = "sleep.json"
    data = read_json(out / "sleep.json", label, errors)
    if not isinstance(data, dict):
        return None
    checked, events = data.get("checked"), data.get("events")
    if checked is not True:
        errors.append(f"{label}: checked must be true (sleep/DarkWake not verified)")
    if not isinstance(events, list):
        errors.append(f"{label}: events must be a list")
    elif events:
        errors.append(f"{label}: {len(events)} sleep/DarkWake event(s) in the measurement interval")
    return {"checked": checked, "events": events if isinstance(events, list) else None}


def file_sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def seed_digest(out, tool, errors):
    """The seed archive's SHA256, computed from the saved file and checked against the recorded seed_sha256."""
    label = f"nochange/{tool}/seed"
    meta = read_json(out / "nochange" / tool / "seed.meta.json", label, errors)
    if not isinstance(meta, dict):
        return None
    recorded = meta.get("seed_sha256")
    archive_name = "seed-cache.tar" if tool == "gokaiju" else "seed-cache.json"
    if not isinstance(meta.get("seed_archive"), str) or Path(meta["seed_archive"]).name != archive_name:
        errors.append(f"{label}: seed_archive must name {archive_name}, got {meta.get('seed_archive')!r}")
        return None
    if not valid_sha(recorded) or recorded == EMPTY_SHA256:
        errors.append(f"{label}: seed_sha256 must be a 64-hex digest of a nonempty archive, got {recorded!r}")
        return None
    archive = out / "nochange" / tool / archive_name
    if not archive.is_file() or archive.stat().st_size == 0:
        errors.append(f"{label}: seed archive missing or empty: {archive.name}")
        return None
    actual = file_sha256(archive)
    if actual != recorded:
        errors.append(f"{label}: seed archive SHA256 {actual} differs from recorded {recorded}")
        return None
    return actual


def load_trial(out, scenario, tool, trial, errors):
    label = f"{scenario}/{tool}/{trial}"
    base = out / scenario / tool
    return {
        "meta": read_json(base / f"{trial}.meta.json", label, errors),
        "report": read_json(base / f"{trial}.json", label, errors),
        "log": read_text(base / f"{trial}.log", label, errors),
    }


def flag_value(argv, name):
    if name not in argv:
        return None
    index = argv.index(name)
    return argv[index + 1] if index + 1 < len(argv) else None


def check_argv(label, tool, trial, argv, errors):
    """The argv must match the runner's shape: target pair last, no diff flag, one worker, and the trial's cache switch."""
    pair = [a[2:] if a.startswith("./") else a for a in argv[-2:]]
    if pair != list(PACKAGES):
        errors.append(f"{label}: argv must end with {list(PACKAGES)}, got {argv[-2:]!r}")
    if any(a in ("-diff", "--diff") or a.startswith(("-diff=", "--diff=")) for a in argv):
        errors.append(f"{label}: argv carries a diff flag")
    if tool == "gokaiju":
        if flag_value(argv, "--workers") != "1":
            errors.append(f"{label}: argv must pass --workers 1")
        cached = "--cache" in argv
        cache_dir = flag_value(argv, "--cache-dir")
        if trial == "off":
            if cached or cache_dir is not None:
                errors.append(f"{label}: uncached argv carries a cache switch")
        elif not cached or not cache_dir:
            errors.append(f"{label}: cached argv needs --cache and a --cache-dir value")
    else:
        if flag_value(argv, "-workers") != "1":
            errors.append(f"{label}: argv must pass -workers 1")
        cache_args = [a for a in argv if a.startswith("-cache=") or a == "--cache=off"]
        if trial == "off":
            if cache_args != ["--cache=off"]:
                errors.append(f"{label}: uncached argv must carry exactly --cache=off, got {cache_args!r}")
        elif len(cache_args) != 1 or cache_args[0] in ("--cache=off", "-cache="):
            errors.append(f"{label}: cached argv must carry one -cache=<path>, got {cache_args!r}")


def check_guard(label, guard, errors):
    """The guard record must prove a valid speed claim, no abort, and no remaining or unreaped children."""
    if not isinstance(guard, dict):
        return
    conditions = guard.get("conditions")
    if not isinstance(conditions, dict) or conditions.get("speed_claims_valid") is not True:
        errors.append(f"{label}: guard.conditions.speed_claims_valid must be true")
    if guard.get("abort_reason") not in (None, ""):
        errors.append(f"{label}: guard aborted: {guard.get('abort_reason')!r}")
    if guard.get("runner_error") not in (None, ""):
        errors.append(f"{label}: guard runner_error: {guard.get('runner_error')!r}")
    if guard.get("remaining_owned_processes") != []:
        errors.append(f"{label}: unreaped or remaining owned processes: {guard.get('remaining_owned_processes')!r}")
    if guard.get("process_cleanup_errors") != []:
        errors.append(f"{label}: guard.process_cleanup_errors must be []")
    if guard.get("descendants_proven_gone") is not True:
        errors.append(f"{label}: guard.descendants_proven_gone must be true")


def check_meta(label, tool, meta, trial, errors):
    """Validates the meta record and returns (seconds, exit, seed, reference kind)."""
    if not isinstance(meta, dict):
        return None, None, None, None
    seconds = meta.get("seconds")
    if not is_number(seconds) or not math.isfinite(seconds) or seconds <= 0:
        errors.append(f"{label}: seconds must be a positive finite number, got {seconds!r}")
        seconds = None
    exit_code = meta.get("exit")
    if not is_int(exit_code):
        errors.append(f"{label}: exit must be an integer, got {exit_code!r}")
        exit_code = None
    argv = meta.get("argv")
    if not isinstance(argv, list) or not argv or not all(isinstance(a, str) for a in argv):
        errors.append(f"{label}: argv must be a nonempty list of strings")
    if isinstance(argv, list) and all(isinstance(a, str) for a in argv):
        check_argv(label, tool, trial, argv, errors)
    if meta.get("guard") is None and meta.get("reference") is None:
        errors.append(f"{label}: meta has neither guard nor reference")
    check_guard(label, meta.get("guard"), errors)
    kind = "guard" if meta.get("guard") is not None else ("reference" if meta.get("reference") is not None else None)
    seed = meta.get("seed_sha256")
    if trial == "off":
        if seed is not None:
            errors.append(f"{label}: uncached off run carries seed_sha256")
        seed = None
    elif not valid_sha(seed) or seed == EMPTY_SHA256:
        errors.append(f"{label}: seed_sha256 must be a 64-hex digest of a nonempty saved cache, got {seed!r}")
    return seconds, exit_code, seed, kind


def analyze_report(label, report, errors):
    if not isinstance(report, dict):
        errors.append(f"{label}: report JSON is not an object")
        return None
    module = report.get("go_module")
    if not isinstance(module, str) or not module:
        errors.append(f"{label}: go_module missing")
        return None
    files = report.get("files")
    if not isinstance(files, list):
        errors.append(f"{label}: files must be a list")
        return None
    identities = {}
    package_mutations = {p: 0 for p in PACKAGES}
    total = 0
    for entry in files:
        name = entry.get("file_name") if isinstance(entry, dict) else None
        mutations = entry.get("mutations") if isinstance(entry, dict) else None
        if not isinstance(name, str) or not isinstance(mutations, list):
            errors.append(f"{label}: malformed file entry")
            continue
        pkg = posixpath.dirname(name)
        if pkg not in package_mutations:
            errors.append(f"{label}: file outside r1/s1: {name}")
        for m in mutations:
            if not isinstance(m, dict) or not is_int(m.get("line")) or not is_int(m.get("column")) \
                    or not isinstance(m.get("type"), str) or not isinstance(m.get("status"), str) or not m["status"]:
                errors.append(f"{label}: malformed mutation in {name}")
                continue
            if m["status"] not in STATUSES:
                errors.append(f"{label}: unexpected mutant status {m['status']!r} in {name}")
            key = (name, m["line"], m["column"], m["type"])
            total += 1
            if key in identities:
                errors.append(f"{label}: duplicate identity {list(key)}")
            identities[key] = m["status"]
            if pkg in package_mutations:
                package_mutations[pkg] += 1
    for p in PACKAGES:
        if package_mutations[p] == 0:
            errors.append(f"{label}: package {p} has no mutations")
    counts = {}
    for k in COUNT_KEYS:
        v = report.get(k, 0)
        if not is_int(v):
            errors.append(f"{label}: {k} is not an integer: {v!r}")
            v = 0
        counts[k] = v
    if counts["mutants_infra_error"] != 0:
        errors.append(f"{label}: mutants_infra_error is {counts['mutants_infra_error']}")
    return {"module": module, "identities": identities, "mutations": total,
            "package_mutations": package_mutations, "counts": counts}


def analyze_gokaiju_log(label, log, module, cache_on, errors):
    if log is None:
        return None
    for line in GOKAIJU_ERROR_RE.findall(log):
        errors.append(f"{label}: CLI error line: {line}")
    if "result cache unavailable" in log:
        errors.append(f"{label}: result cache unavailable")
    headers = CACHE_SUMMARY_RE.findall(log)
    packages = CACHE_PACKAGE_RE.findall(log)
    if not cache_on:
        if headers or packages:
            errors.append(f"{label}: cache output in an uncached run")
        return None
    if len(headers) != 1:
        errors.append(f"{label}: expected one cache summary line, found {len(headers)}")
        return None
    hits, reused = int(headers[0][0]), int(headers[0][1])
    seen = {}
    for pkg, state, reason in packages:
        if pkg in seen:
            errors.append(f"{label}: duplicate cache line for {pkg}")
            continue
        seen[pkg] = {"state": state, "reason": reason}
    expected = {f"{module}/{p}" for p in PACKAGES}
    if set(seen) != expected:
        errors.append(f"{label}: cache lines for {sorted(seen)}, expected {sorted(expected)}")
    by_pkg = {p: seen[f"{module}/{p}"] for p in PACKAGES if f"{module}/{p}" in seen}
    hit_names = [p for p in PACKAGES if by_pkg.get(p, {}).get("state") == "hit"]
    if hits != len(hit_names):
        errors.append(f"{label}: summary says {hits} hit packages, package lines show {len(hit_names)}")
    return {
        "hit_packages": hits,
        "reused_mutants": reused,
        "packages": by_pkg,
        "hit_names": hit_names,
        "per_mutant_hits": "not emitted: gokaiju reports hit, miss or bypass per package",
        "per_mutant_misses": "not emitted: gokaiju reports miss or bypass per package",
    }


def check_gokaiju_expectations(label, scenario, trial, cache, package_mutations, errors):
    expected_reused = sum(package_mutations[p] for p in cache["hit_names"])
    if cache["reused_mutants"] != expected_reused:
        errors.append(f"{label}: reused {cache['reused_mutants']} mutants, hit packages hold {expected_reused}")
    if trial not in MEASURED:
        return
    states = {p: cache["packages"].get(p, {}) for p in PACKAGES}
    if scenario == "nochange":
        for p in PACKAGES:
            if states[p].get("state") not in ("hit", "bypass"):
                errors.append(f"{label}: unedited package {p} was {states[p].get('state')!r} "
                              f"({states[p].get('reason') or 'no reason'}); expected hit or bypass")
        if not any(states[p].get("state") == "hit" for p in PACKAGES):
            errors.append(f"{label}: nochange measured run hit no package")
    else:
        if states["r1"].get("state") != "hit":
            errors.append(f"{label}: unedited package r1 was {states['r1'].get('state')!r}; expected hit")
        if states[EDITED_PACKAGE].get("state") not in ("miss", "bypass"):
            errors.append(f"{label}: edited package s1 was {states[EDITED_PACKAGE].get('state')!r}; "
                          "expected miss or bypass")




def check_gomutants_cache(label, trial, counts, mutations, errors):
    cached = counts["mutants_cached"]
    if trial == "off":
        if cached != 0:
            errors.append(f"{label}: uncached run reports mutants_cached {cached}")
    else:
        bound = mutations - counts["mutants_not_covered"]
        if cached < 0 or cached > bound:
            errors.append(f"{label}: mutants_cached {cached} outside 0..{bound} "
                          "(mutations minus NOT COVERED, which gomutants never caches)")
        if trial in MEASURED and cached == 0:
            errors.append(f"{label}: no mutants served from cache")
    return {
        "mutants_cached": cached,
        "per_mutant_hits": "not emitted: gomutants JSON has only the mutants_cached total",
        "per_mutant_misses": "not emitted: gomutants JSON has only the mutants_cached total",
    }


def compare_with_reference(label, row, report, ref_row, ref_report, errors):
    diffs = []
    if report["module"] != ref_report["module"]:
        errors.append(f"{label}: go_module {report['module']!r} differs from off {ref_report['module']!r}")
    if row["exit"] != ref_row["exit"]:
        errors.append(f"{label}: exit {row['exit']} differs from off exit {ref_row['exit']}")
    ids, ref_ids = report["identities"], ref_report["identities"]
    for key in sorted(set(ids) | set(ref_ids)):
        a, b = ref_ids.get(key), ids.get(key)
        if a != b:
            diffs.append({"identity": list(key), "ref": a, "other": b})
    if diffs:
        first = diffs[0]
        errors.append(f"{label}: {len(diffs)} identity/status difference(s) from off; first: "
                      f"{first['identity']} off={first['ref']!r} trial={first['other']!r}")
    return diffs


def analyze_trial(out, tool, scenario, trial, ref, expected_seed, errors):
    label = f"{scenario}/{tool}/{trial}"
    loaded = load_trial(out, scenario, tool, trial, errors)
    seconds, exit_code, seed, kind = check_meta(label, tool, loaded["meta"], trial, errors)
    row = {
        "scenario": scenario, "tool": tool, "trial": trial,
        "seconds": seconds, "exit": exit_code, "seed_sha256": seed,
        "reference_kind": kind, "go_module": None, "mutations": None,
        "package_mutations": None, "counts": None, "cache": None,
        "differences": None, "equal_to_off": None,
    }
    if exit_code is not None and exit_code not in EXIT_SUCCESS[tool]:
        errors.append(f"{label}: exit {exit_code} is not a completed run for {tool}")
    report = analyze_report(label, loaded["report"], errors)
    if report is None:
        return row, None
    row.update(go_module=report["module"], mutations=report["mutations"],
               package_mutations=report["package_mutations"], counts=report["counts"])
    cache_on = trial != "off"
    if tool == "gokaiju":
        cache = analyze_gokaiju_log(label, loaded["log"], report["module"], cache_on, errors)
        if cache_on and cache is not None:
            check_gokaiju_expectations(label, scenario, trial, cache, report["package_mutations"], errors)
        row["cache"] = cache
    else:
        row["cache"] = check_gomutants_cache(label, trial, report["counts"], report["mutations"], errors)
    if cache_on:
        if expected_seed is None:
            errors.append(f"{label}: nochange seed digest unavailable for comparison")
        elif seed != expected_seed:
            errors.append(f"{label}: restored seed_sha256 {seed!r} differs from nochange seed {expected_seed!r}")
    if trial == "off":
        row["differences"] = []
        row["equal_to_off"] = None
        return row, report
    if ref is None or ref[1] is None:
        errors.append(f"{label}: no uncached off report in {scenario} to compare with")
        return row, report
    ref_row, ref_report = ref
    diffs = compare_with_reference(label, row, report, ref_row, ref_report, errors)
    row["differences"] = diffs
    row["equal_to_off"] = not diffs and row["exit"] == ref_row["exit"] and report["module"] == ref_report["module"]
    return row, report


def median_or_none(values):
    return round(statistics.median(values), 6) if values else None


def build_timings(rows):
    timings = {}
    for tool in TOOLS:
        timings[tool] = {}
        for scenario in SCENARIOS:
            by_trial = {r["trial"]: r for r in rows if r["tool"] == tool and r["scenario"] == scenario}
            measured = [by_trial[t]["seconds"] for t in MEASURED]
            off = by_trial["off"]["seconds"]
            entry = {
                "uncached_baseline_seconds": off,
                "uncached_baseline_median": off,
                "cached_run_seconds": measured,
                "cached_median": median_or_none(measured),
            }
            if scenario == "nochange":
                entry["seed_seconds"] = by_trial["seed"]["seconds"]
            timings[tool][scenario] = entry
    return timings


def verify(out):
    errors = []
    environment = check_environment(out, errors)
    safety = check_safety(out, errors)
    sleep = check_sleep(out, errors)
    expected_seed = {tool: seed_digest(out, tool, errors) for tool in TOOLS}
    rows = []
    for tool in TOOLS:
        for scenario in SCENARIOS:
            ref = None
            for trial in SCENARIO_TRIALS[scenario]:
                row, report = analyze_trial(out, tool, scenario, trial, ref, expected_seed[tool], errors)
                if trial == "off":
                    ref = (row, report)
                rows.append(row)
    accepted = not errors
    return {
        "schema": "cache-pair-verify/1",
        "accepted": accepted,
        "rejections": errors,
        "pinned_commit": PIN_COMMIT,
        "environment": environment,
        "safety": safety,
        "sleep": sleep,
        "rows": rows,
        "timings": build_timings(rows) if accepted else None,
        "timings_withheld": None if accepted else "comparison rejected; no timings published",
    }


def main(argv):
    if len(argv) != 2:
        print("usage: python3 bench/cache_pair_verify.py OUTPUT_DIR", file=sys.stderr)
        return 2
    out = Path(argv[1])
    if not out.is_dir():
        print(f"REJECTED: output directory missing: {out}", file=sys.stderr)
        return 1
    summary = verify(out)
    text = json.dumps(summary, indent=2, sort_keys=True, ensure_ascii=False) + "\n"
    (out / "summary.json").write_text(text, encoding="utf-8")
    for reason in summary["rejections"]:
        print(f"REJECTED: {reason}", file=sys.stderr)
    if summary["accepted"]:
        print("accepted: summary.json written")
        return 0
    print(f"rejected: {len(summary['rejections'])} reason(s); see summary.json", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
