# 2026-11-27, Apple M2

Raw output of `bench/compare.sh gokaiju` (timed runs of the three tools, the
verdict comparison and the arbitration) and of `bench/compare.sh --oracle
gokaiju/<package>` for six packages of gokaiju itself, copied from
`bench/work/results/gokaiju/`. The target is commit `fe9f8fc` of this
repository; the gokaiju that was timed was built from the same source plus the
benchmark changes (the packages under `internal/` are identical).

Machine: Apple M2, 8 logical CPUs, 24 GB, macOS 26.4.1, on AC power. 8 workers,
3 runs per tool, Go 1.25.7 for the targets, `GOFLAGS=-count=1`. The 1-minute
load average was 2.7 at the start; it rose to about 12 while `pipeline` ran
(its tests start `go build`). Paths in the files are those of the machine that
made them.

`times-<tool>.txt` holds seconds per run, `compare.txt` the verdict comparison,
`arbitration.txt` the arbitrated mutants (none here), `oracle.txt` the check of
every gokaiju mutant against `go test`, `env.txt` and `oracle-env.txt` the
settings. `left-behind-*.txt` lists files a run left in the clone before the
script restored it: in `gobuild`, every gomutants run and the oracle left
`internal/gobuild/overlay.json`. Both run the mutated code in the original tree;
a mutant of `internal/gobuild` (not identified) writes that file into the
package directory. gokaiju and gremlins test in copies and left nothing.

| Package | Mutants | gokaiju | gremlins | gomutants | oracle |
| --- | ---: | ---: | ---: | ---: | --- |
| report | 37 | 1.24 s | 13.45 s (10.82×) | 8.06 s (6.48×) | 37 checked, 0 differences |
| procgroup | 7 | 16.26 s | 9.23 s (0.57×) | 21.02 s (1.29×) | 7 checked, 0 differences |
| sandbox | 28 | 4.19 s | 10.67 s (2.55×) | 7.24 s (1.73×) | 28 checked, 0 differences |
| gobuild | 28 | 11.06 s | 22.30 s (2.02×) | 16.09 s (1.45×) | 28 checked, 0 differences |
| pipeline | 82 | 90.96 s | 149.18 s (1.64×) | 109.91 s (1.21×) | 82 checked, 0 differences |
| gitdiff | 50 | 6.06 s | 15.94 s (2.63×) | 13.80 s (2.28×) | 50 checked, 0 differences |

No mutant needed arbitration: where gokaiju and another tool both gave
`KILLED` or `LIVED`, they agreed (`verdict_mismatches: 0`, `unstable: 0` for
every package).

`procgroup` fails the pass criterion (gremlins is faster). One mutant changes
`waitDelay = 2 * time.Second` to `2 / time.Second`, which is 0; `Wait` then
does not return while a descendant holds the output pipe, and the test fails
after 10 s (`KILLED`). gremlins reports it `NOT COVERED` (Go's coverage does not
mark a constant declaration as executed) and does not run it.

An earlier measurement the same day on commit `3259880` had procgroup at
gokaiju 28.56 s, gremlins 9.52 s (0.33×), gomutants 42.84 s. In that commit the
test only checked the time after `Wait` returned, so with this mutant it hung
until the tool's time limit (`TIMED OUT`), and its cleanup used the code under
test, leaving `sleep` processes behind. Commit `fe9f8fc` fixed the test (it now
fails after 10 s and stops its `sleep` itself) and every package was measured
again. Even so, 3 `sleep` processes were left during the procgroup runs of this
measurement (presumably from test processes a tool killed before their cleanup
ran; not traced).
