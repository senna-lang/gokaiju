# Re-runs, Apple M2 (2026-11-27 and 2026-11-28)

Raw output of `bench/compare.sh --rerun uuid` and `--rerun cobra`: the time
to run each tool again after a previous run, with no change and with one
edited line. See "Re-runs" in `bench/README.md` for the method.

Machine: Apple M2, 8 logical CPUs, 24 GB, macOS 26.4.1. 8 workers, 3 runs per
mode, Go 1.25.7 for the targets, `GOFLAGS=-count=1`, gremlins
`--timeout-coefficient 10`. gokaiju was built from this repository with
`main.go` and `internal/` as in `fe9f8fc`. Paths in the files are those of the
machine that made them.

- uuid: 2026-11-27 from 23:49 JST, on AC power, no sleep.
- cobra: 2026-11-28 from 10:26 JST. The lid was closed at 10:34; Adrafinil's
  thermal cutout put the Mac to sleep from 10:34:50 to 10:48:18
  (`pmset -g log`). That interval falls inside one run only, `nochange`
  `gremlins-diff` run 1 (953 s); it is left out below. From 10:34 the Mac ran
  on battery (Low Power Mode off). An earlier cobra attempt in the night of
  2026-11-27 slept for most of its `edit` scenario and is not kept; one that
  morning failed when the disk filled (the Go build cache had grown to 88 GB).

Edits (semantics unchanged, not committed): cobra `command.go`
`if len(missingFlagNames) > 0 {` -> `if 0 < len(missingFlagNames) {`; uuid
`uuid.go` `if len(s) == 36 {` -> `if 36 == len(s) {`.

Median seconds of 3 runs:

| target | scenario | gokaiju | gokaiju `--diff HEAD` | gremlins | gremlins `--diff HEAD` | gomutants, cache | gomutants, cache + `-changed-since HEAD` |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| uuid | no change | 10.4 | 0.16 | 38.7 | 38.4 | 3.9 | 2.6 |
| uuid | one edit | 11.5 | 2.4 | 40.4 | 1.9 | 30.7 | 4.5 |
| cobra | no change | 7.2 | 0.19 | 168.5 | 177.4, 197.9¹ | 4.2 | 2.4 |
| cobra | one edit | 14.7 | 2.7 | 232.5 | 3.4 | 159.6 | 8.8 |

¹ The two runs that did not span the sleep.

What the reports show:

- With no change, gremlins `--diff HEAD` ran every mutant (uuid 123, cobra
  556), the same as without `--diff`.
- With no change, gomutants with its cache skipped what it had cached
  (`Cached: 413 (skipped)` on cobra, 109 on uuid). After the edit,
  no cached skips were reported (no `Cached:` line). On cobra 116 of its 461
  mutants were `TIMED OUT` in that mode (1 with no change); uuid had 2. The
  cause was not traced, so those times do not represent equivalent completed work.
- The `--diff` / `-changed-since` modes ran the mutants on the edited line:
  uuid 1, cobra 2 (all `KILLED`).
- gomutants' cache was seeded after one run with `--cache=off`; in a first try
  the cache was seeded by its first run, which timed out on 50 of 120 uuid
  mutants, and the cached re-run then reported those 50 again.

These re-runs were not independently oracle-checked or arbitrated; their raw
statuses are preserved, including timeouts. The first-run oracle checks in the
other result directories do not establish correctness for these edited runs.
`summary.txt` is the script's unfiltered output (including the sleep-spanning
run); `measurement-validity.json` records the exclusion used for the table here.
