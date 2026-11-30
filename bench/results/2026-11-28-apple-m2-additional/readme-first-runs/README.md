# First-run records used in the README: Avito and Ooze

Use the [ten replacement Avito timings](avito-remeasure.json) for Cobra, pipeline and gitdiff (runs 1–3 each), and uuid (run 3). Use the original records below for the other 14 Avito timings and all Ooze timings. For each tool and package, take the median of three `seconds` values and count native mutants **once**. For gokaiju's six packages, sum the six medians and the six counts separately. The tools did not generate the same set of mutants.

| Target | Avito go-mutesting v2.3.1 (serial) | Ooze `87c15dcb` (8 workers) |
| --- | --- | --- |
| Cobra `adbc8813` | [Three run summaries](avito/cobra/) | [Three runs](ooze/cobra.json) |
| uuid `2d3c2a9c` | [Three run summaries](avito/uuid/) | [Three runs](ooze/uuid.json) |
| gokaiju `fe9f8fcf` | [report](avito/report/), [procgroup](avito/procgroup/), [sandbox](avito/sandbox/), [gobuild](avito/gobuild/), [pipeline](avito/pipeline/), [gitdiff](avito/gitdiff/) | [18 runs and package medians](ooze/self6.json) |

The ten original Avito runs that exceeded the historical host-load threshold remain archived below the `avito/` directory, but are no longer used for timing. Replacements used the original binaries, package revisions, Go 1.25.7 and per-target `GOMAXPROCS`. The CPU cutoff was 4 cores outside the runner's process tree; neither Avito's own load nor host load average invalidated a run. Across 729 samples during the ten accepted measurements, external CPU peaked at 2.671 cores. One uuid attempt exited normally but was excluded before retry because wall and monotonic elapsed times differed by 4.003 s. All replacement mutant counts matched the originals. The linked JSON contains per-trial conditions and native report hashes; process names are kept private.

Earlier exploratory runs used different conditions; their Ooze timings are not the README values.

## Verdict check against gokaiju and `go test`

All 48 runs behind the table (Ooze 24, Avito 24) were compared with the gokaiju report of the same commit; [summary](verdicts/summary.json). Disputed KILLED/LIVED verdicts were run with `go test`.

- **No mutant where `go test` sided with Avito or Ooze against gokaiju.** Every mapped mutant decided KILLED/LIVED by both tools agreed, except uuid `version7.go:93:15` in Avito runs 1 and 2 (gokaiju LIVED, Avito KILLED): `go test` both passed and failed on it, so it is unstable. Like `version7.go:96:19`, it is a time calculation whose result depends on the clock.
- Every native mutant of both tools mapped to a gokaiju identity (0 unmapped). Mutants that only one tool decides are not compared: gokaiju's `NOT COVERED`, `NOT VIABLE` or `TIMED OUT` against the other tool's KILLED/LIVED. Avito and Ooze count build failures and timeouts as KILLED.
- Avito sandbox has no comparable mutant: all 7 are `NOT VIABLE` or `TIMED OUT` in gokaiju, so the comparator exits 1 for an empty comparison, recorded as such.
- Ooze's native log prints only surviving mutants. Killed identities are inferred from the set an earlier Ooze run generated for the same commit and package, only when the survivor set and the log's counts fit; see [bench/README.md](../../../README.md).

This public record contains the timing summaries above and the aggregate
verdict audit. Original drivers, logs and native reports are not included.
