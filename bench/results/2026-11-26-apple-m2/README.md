# 2026-11-26, Apple M2, test result cache off

Raw output of `bench/compare.sh` (timed runs of the three tools, the verdict
comparison and the arbitration) and of `bench/compare.sh --oracle` for cobra
and uuid. The numbers in the README come from here.

Machine: Apple M2, 8 logical CPUs, 24 GB, macOS 26.4.1, on AC power. 8 workers,
3 runs per tool, Go 1.25.7 for the targets, gremlins `--timeout-coefficient 10`.
gokaiju was built from commit `6ecd278` (`main.go` and `internal/` are the same
as in `c0ed898`). Measured 2026-11-26 from 22:45 JST.

Every tool and every `go` command ran with `GOFLAGS=-count=1`, so no `go test`
result came from the test cache (the build cache stayed on). `env.txt` does not
record this: the script did not write `GOFLAGS` there yet. The 1-minute load
average was 3.7 at the start; other processes on the machine used about 1.7
CPUs (median) during the run. Paths in the files are those of the machine that
made them.

`times-<tool>.txt` holds seconds per run, `compare.txt` the verdict comparison,
`arbitration.txt` the arbitrated mutants, `oracle.txt` the check of every
gokaiju mutant against `go test`. `compare.txt` and `arbitration.txt` were
produced again from the same reports with `bench/compare.sh --report-only`
after arbitration history was added (commit `5b924e6`), so that uuid's
clock-dependent mutant is reported as unstable.

| Target | Mutants | gokaiju | gremlins | gomutants | oracle |
| --- | ---: | ---: | ---: | ---: | --- |
| cobra | 441 | 6.94 s | 182.77 s (26.35×) | 126.64 s (18.26×) | 441 checked, 0 differences |
| uuid | 115 | 11.96 s | 43.43 s (3.63×) | 29.93 s (2.50×) | 115 checked, 0 differences |

cobra: 10 mutants were arbitrated, all `LIVED` in gokaiju and gremlins and
`KILLED` in gomutants; `go test` passed on each (`LIVED`). uuid: 2 arbitrated;
`version7.go:96:19` passed `go test` (`LIVED`, as gokaiju said; gremlins and
gomutants said `KILLED`), `version7.go:93:15` passed and failed in different
runs (unstable, it depends on the clock).

The earlier measurement in `../2026-11-26-apple-m3` did not turn the test
cache off. gremlins sets its time limits from a first `go test` run, and a run
served from the cache makes them far too short; there gremlins reported 15 to
20 of uuid's 123 mutants `TIMED OUT` (2 here), most likely for that reason.
