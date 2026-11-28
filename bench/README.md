# bench

`bench/compare.sh` times gokaiju against gremlins and gomutants and checks that
their verdicts agree. Targets (commits pinned in the script): `spf13/cobra`,
`google/uuid`, and six packages of gokaiju itself (`gokaiju/report`,
`gokaiju/procgroup`, `gokaiju/sandbox`, `gokaiju/gobuild`, `gokaiju/pipeline`,
`gokaiju/gitdiff`, one package each; `internal/runner`, `internal/schemata`
and the root package are left out because gokaiju alone needs 9 to 22 minutes
per run on them).

```
bench/compare.sh                  # every target
bench/compare.sh uuid             # one target
bench/compare.sh gokaiju          # the six gokaiju/* targets
bench/compare.sh gokaiju/report   # one of them
RUNS=1 WORKERS=4 bench/compare.sh uuid
bench/compare.sh --report-only [target]   # no timed runs: reuse bench/work/results/
```

`--report-only` reads the JSON reports and times of the last run in
`bench/work/results/<target>/` and only repeats the verdict comparison and the
arbitration (about three `go test` runs per disputed mutant).

It needs network access the first time. Everything it creates is in
`bench/work/` (git-ignored): `bin/` tools, `src/` clones (the `gokaiju/*`
targets share `src/gokaiju`), `results/<target>/` raw output
(`<tool>-run<N>.json` and `.log`, `times-<tool>.txt`, `compare.txt`,
`env.txt`). Arbitration history is kept separately in
`bench/work/arbitration-history.json`, so replacing measurement results does
not erase previously observed instability. Run one writer at a time.

Before the timed runs of a target, the clone must be clean (`git status --porcelain
--untracked-files=all` empty); otherwise the target fails and the files are listed,
since a dirty clone is left over from an aborted run and is not cleaned silently.
After every timed run of a tool, and after each oracle run (gokaiju, then
benchcmp), files left in the clone are not a failure: their list is written to
`results/<target>/left-behind-<tool>-run<N>.txt` (`left-behind-oracle-gokaiju.txt`
and `left-behind-oracle.txt` for the oracle), and the clone is restored with
`git checkout -- .` and `git clean -fd` (ignored files are kept), so the next tool
tests the same tree. The report prints one `left_behind:` line per record. A
restore that leaves the clone dirty fails the target.

## Oracle: all mutants against `go test`

```
bench/compare.sh --oracle uuid     # about 115 mutants x ~1.5 s: a few minutes
ORACLE_RUNS=3 bench/compare.sh --oracle uuid
```

The arbitration above only looks at mutants where gokaiju and another tool
both say KILLED or LIVED, so a wrong NOT COVERED, NOT VIABLE or TIMED OUT would
go unnoticed. `--oracle` closes that gap: it runs gokaiju once (no timing, no
other tool) and checks **every** mutant of its report. Each mutant is applied
through an overlay and tested with `go test -count=1 -failfast` one at a time,
`ORACLE_RUNS` times (default 1). One whose verdict differs from gokaiju's
status is tested three more times. The first and repeated outcomes are all
retained: a disagreement between them is `unstable`, not a stable verdict
selected from the last three runs. Matching history also participates in the
decision. Unstable entries are printed with their mutation keys and are not
counted as mismatches.

| gokaiju status | agrees with oracle verdict |
| --- | --- |
| `KILLED` | `KILLED` |
| `LIVED` | `LIVED` |
| `NOT VIABLE` | `NOT VIABLE` (compile error) |
| `NOT COVERED` | `LIVED` (no test reaches it, so it must survive) |
| `TIMED OUT` | `TIMED OUT`: `go test` also hit its `-timeout` |

The time limit of the mutated runs is 10 times the time of the unmutated
tests (measured after one warm-up run) plus 5 seconds. A reported mutant whose
operator is not at its position is a mismatch (`CANNOT APPLY`).

Output: a table (gokaiju status by oracle verdict), one `ORACLE MISMATCH` line
per disagreement, and `oracle_checked`, `oracle_unstable`, `oracle_mismatches`.
All of it is also in `results/<target>/oracle.txt`. The exit status is 0 only
when `oracle_mismatches` is 0. If gokaiju does not build at the moment (someone
is editing it), the last binary in `bench/work/bin/gokaiju` is used and the
output says so. cobra has 441 mutants; expect a long run.

## Re-runs

```
bench/compare.sh --rerun cobra     # or uuid
WORKERS=8 RUNS=1 bench/compare.sh --rerun uuid
```

The timed comparison above runs each tool on a clean cache. `--rerun` measures
the case where a tool keeps results between runs. Only `cobra` and `uuid` are
accepted. It times these modes on the same package:

- `gokaiju-full`, `gremlins-full`: the first-run commands, for reference.
- `gokaiju-diff`: `gokaiju --diff HEAD`.
- `gremlins-diff`: `gremlins unleash --diff HEAD`.
- `gomutants-cache`: gomutants with a result cache file instead of `--cache=off`.
- `gomutants-cache-since`: the same, plus `-changed-since HEAD`.

Two scenarios run in order. `nochange` times the unedited tree. `edit` applies
one uncommitted edit from the table `RERUN_EDITS` in the script (cobra:
`if 0 < len(missingFlagNames) {`; uuid: `if 36 == len(s) {`). The edit must
occur exactly once in the file and the target's tests must pass on the edited
tree. Before timing, the tests run once, gomutants runs once with `--cache=off`
(in a first try its first run on uuid timed out on 50 of 120 mutants, and a
cache seeded from that run kept those verdicts), and then once more with an
empty cache to create a seed copy. Each gomutants run starts from that seed
copy, so the cache state is the same for every run, as after a previous run on
the unedited tree. Between runs the clone is restored
to its scenario state; anything else a tool left behind is recorded as
`left-behind-*.txt` and reverted, the same as in the timed comparison.

Output goes to `results/<target>/rerun/`: `env.txt` (commands and versions),
`<scenario>/times-<mode>.txt`, `<scenario>/<mode>-run<N>.json` and `.log`,
`summary.txt`, and any `failed-*` or `left-behind-*` files. A run that exits
non-zero or writes no report is recorded as `failed-*` and the target fails.
The edit's diff is kept as `edit.diff`.

The first-run measurement wipes `results/<target>/`, so it also deletes
`rerun/`. Re-run results are only comparable within the same conditions
(`env.txt`). `gremlins unleash --diff` can mark mutants as SKIPPED: it can
skip changed lines when one hunk holds several separate edits, and it can
miss paths when run from a module root. The summary prints the observed
status counts. A run where every mutant is SKIPPED is not a measurement. No
tool flag is changed to avoid this. In a first try, `gremlins unleash --diff
HEAD` with no change did not skip anything: it ran all 123 uuid mutants.

## Conditions

- Targets are built and tested with Go `go1.25.7` (`TARGET_GOTOOLCHAIN`).
- The script reads the caller's effective `GOFLAGS` through `go env`, including
  values stored with `go env -w`, and appends `-count=1` for every tool and
  child Go command. This disables test-result caching, not the
  compilation cache. A cached coverage run would make gremlins derive its
  timeout from cache-lookup time instead of running the tests. New measurements
  record effective target flags in `env.txt`; oracle runs record
  `oracle-env.txt`. Report-only mode does not rewrite old measurement settings
  or pretend an unrecorded cache setting was measured.
- gremlins gets `--timeout-coefficient 10` (`GREMLINS_TIMEOUT_COEFFICIENT`).
  This is the same coefficient, not the same absolute timeout, as gokaiju:
  gremlins uses coverage-command wall time times the coefficient for its outer
  process deadline, while gokaiju adds 2 seconds to measured test time times
  the coefficient. gremlins' default is so tight that, on 8 workers, it
  finished uuid in 10-12 s with 96 of 123 mutants `TIMED OUT`, 1 `KILLED` and
  0 `LIVED` (cobra: 313 of 556 `TIMED OUT`). With the coefficient at 10 it
  took 28.0 s with 80 `KILLED`, 15 `LIVED`, 26 `NOT COVERED` and 2 `TIMED OUT`;
  at 20, 31.8 s with 78 `KILLED`, 15 `LIVED`, 26 `NOT COVERED` and 4
  `TIMED OUT`. The coefficient used is printed with the results and kept in
  `results/<target>/env.txt`.
- Five mutation types: ARITHMETIC_BASE, CONDITIONALS_BOUNDARY,
  CONDITIONALS_NEGATION, INCREMENT_DECREMENT, INVERT_NEGATIVES. gremlins
  v0.6.0 runs these by default; gomutants v0.7.3 gets `-only=...`.
- The same `WORKERS` (default: logical cores) for all three; gomutants runs
  with `--cache=off`; gremlins receives the coefficient described above.
- `go test` of the target runs once per tool before timing starts. Each tool
  is then run `RUNS` times (default 3) with the order rotated between runs;
  the median wall-clock time is reported.
- Run on a quiet machine. gremlins' timeouts are tight, and under load it
  reports almost every mutant as TIMED OUT (the script warns when the load
  average is above half of `WORKERS`).

## Comparing verdicts

`bench/cmd/benchcmp` reads the JSON of the last run of each tool and matches
mutants by (file, line, column, type). Only mutants that both gokaiju and the
other tool report as `KILLED` or `LIVED` are compared. The tools agree on
columns (1-based byte of the operator) and type names. File names differ when
the package is not the module root: gokaiju writes them relative to the module
(`internal/report/report.go`), gremlins and gomutants relative to the package
directory (`report.go`). The program joins a name that is not already under the
package directory to it, strips `./` and the module prefix, and treats
`NOT_COVERED` like `NOT COVERED`.

gremlins reports a binary `-` as ARITHMETIC_BASE and as INVERT_NEGATIVES and a
unary `-` as both too; gokaiju and gomutants report a unary `-` only as
INVERT_NEGATIVES. Those extra gremlins mutants show up as "only in gremlins"
and are not compared. A comparison with zero matched mutants fails, so a
broken run cannot look like agreement.

### Arbitration

A disagreement does not by itself mean gokaiju is wrong, so each disputed
mutant (once, even if both tools dispute it) is decided by the real tests:

1. the mutation is applied to the source through a `go build` overlay (the
   clone is not written; the replacement table is gremlins', see
   `replacements` in `bench/cmd/benchcmp/arbitrate.go`);
2. `go test -count=1 -failfast <package>` runs three times, one at a time,
   with the same `GOTOOLCHAIN` as the measurement;
3. the current outcomes are combined with previous outcomes for the same
   mutation and execution context. With no conflicting history, three failures
   mean `KILLED`, three passes mean `LIVED`, and a compile error means
   `NOT VIABLE`. Mixed outcomes mean `UNSTABLE` and remain unstable even if
   three later runs agree. Three agreeing samples do not prove a test cannot
   be flaky.

An operator that cannot be found at the reported position, or that has no
replacement for the reported type, stops the run with an error. A replacement
that would fuse with a neighbouring token (`a +-b` with `+` -> `-` would become
`a --b`; `x**p` with `*` -> `/` would open a comment) gets a space, and the
result must scan as the original token stream with only that operator changed.

A non-zero `go test` exit only counts as a failing test (`KILLED`) when its
output shows the tests ran and failed: a `--- FAIL` line, or the package result
line `FAIL<tab>pkg<tab>0.3s` (which `go test` prints only after the test binary
ran: test failures, panics, `os.Exit(1)` and `log.Fatal` all end that way). A
compile error is `[build failed]` / `[setup failed]` together with a
`file.go:line:col:` message. `go test`'s own time limit is a timeout. Anything
else (missing package, bad toolchain or overlay, link error, `signal: killed`,
no output) is not a verdict: the run stops with exit status 2 and the end of
the output.

Counts printed per target (the list is in `results/<target>/arbitration.txt`):

- `arbitrated`: disputed mutants.
- `unstable`: arbitrations with mixed results; they are left out of the other
  counts. (uuid's `version7.go` depends on the clock, so some of its mutants
  change verdict between runs.)
- `other_tool_wrong`: sum, over the arbitrated stable mutants, of the other
  tools whose KILLED/LIVED status differs from the verdict (per-tool counts are
  printed as `other_tool_wrong_<tool>`). A tool that agreed with gokaiju on a
  mutant gokaiju got wrong counts here too.
- `verdict_mismatches`: stable verdicts (`KILLED`, `LIVED` or `NOT VIABLE`)
  that differ from gokaiju's status.

### Retaining and importing observations

Both `benchcmp compare` and `benchcmp oracle` accept `-history FILE`. The
script supplies the persistent history file automatically. Current tests
still run; history is not a result cache and never skips arbitration.
Output distinguishes the current `runs` from previous `history` outcomes.

History is partitioned by target revision, source/test-resource content,
package selection, target Go version and build settings, `GOMAXPROCS`, and
the actual test flags. Oracle deadlines are part of that identity: an outcome
under one timeout must not contaminate a run with another timeout or ordinary
comparison arbitration.

The content digest includes module files, permissions, and symbolic-link
targets, but excludes `.git`. The identity does not capture wall-clock time,
background load, arbitrary environment variables, or changes to external
dependencies and symbolic-link targets outside the module. It is not a
hermetic execution guarantee. The history file must be outside the target
module directory.

To reuse real observations without repeating timed measurements:

```sh
bench_goflags="$(go env GOFLAGS)"
bench_goflags="${bench_goflags:+$bench_goflags }-count=1"
GOTOOLCHAIN=go1.25.7 GOFLAGS="$bench_goflags" bench/work/bin/benchcmp history-context \
  -dir bench/work/src/uuid -pkg .
GOTOOLCHAIN=go1.25.7 GOFLAGS="$bench_goflags" bench/work/bin/benchcmp history-import \
  -dir bench/work/src/uuid -pkg . \
  -history bench/work/arbitration-history.json -evidence evidence.json
bench/compare.sh --report-only
```

An evidence file has `version: 1`, a `context` object copied from
`history-context`, and an `observations` array. Each observation contains
`file`, `line`, `column`, `type`, and a nonempty set of unique `outcomes`
(`PASS`, `FAIL`, `BUILD`, or `TIMEOUT`). Use outcomes from actual test
executions under that context, not tool verdicts or unrelated exit codes.
These commands describe ordinary comparison arbitration; oracle runs
automatically use their measured deadline-specific contexts.

Imports reject mismatched contexts, invalid mutation sites, malformed input,
and incompatible histories without overwriting history. Reimporting the same
outcome set is idempotent. Outcomes are retained as a set, not fabricated
repetition counts. There are no mutation-location exclusion lists.
Execution or setup errors abort without committing partial observations from
that command. Completed commands and explicit imports are the retained
evidence. The history format version must be bumped if mutation replacement
semantics change, so results from different mutation definitions are not reused.


## A tool that decided too little is not a measurement

For every other tool, `benchcmp` prints `decided_<tool>: N of M`: N is the
number of mutants it reported `KILLED` or `LIVED`, M the number it reported
minus those `NOT COVERED`. When N is under half of M (`enoughDecided`) it also
prints `insufficient_<tool>: N of M`, and the script fails the target with
`FAIL <target>: <tool> decided only N of M mutants; its time is not a
measurement`. A tool that timed out on most mutants ran fast because it did
not run the tests, so its time says nothing. This is on top of the check that
at least one mutant is decided by both gokaiju and the tool.

## Pass criteria

The script prints, per target, `speedup_vs_gremlins` and `speedup_vs_gomutants`
(other median / gokaiju median), then `arbitrated`, `unstable`,
`other_tool_wrong` and `verdict_mismatches`. Pass: cobra both speedups >= 3.0,
uuid and every `gokaiju/*` target both > 1.0, and `verdict_mismatches: 0` on
every target.

`gokaiju/procgroup` is known to fail (gremlins was faster in the 2026-11-27
measurement, 0.57×): one of its mutants makes a test fail only after 10 s,
and gremlins does not run that mutant (see
`results/2026-11-27-apple-m2/README.md`). The criterion is kept as it is, so
`bench/compare.sh` with no target, or with `gokaiju`, exits 1.

## Published measurement records

The recorded timings, verdicts, and historical development revision IDs are
unchanged. Personal home-directory paths in the published metadata are replaced
with `<HOME>`, and the original private repository URL with
`<original-private-development-repository>`. The public repository has a fresh
history; the recorded development revisions are not public checkout references.
The target commit in `compare.sh` points to the corresponding public source
snapshot instead. These redactions do not change any measured result.
