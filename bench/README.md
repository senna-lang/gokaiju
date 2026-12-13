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

## Additional native workloads

```sh
bash bench/compare.sh --additional --prepare
bash bench/compare.sh --additional --smoke
RUNS=3 WORKERS=1 bash bench/compare.sh --additional uuid
RUNS=3 WORKERS=1 bash bench/compare.sh --additional cobra
RUNS=3 WORKERS=1 bash bench/compare.sh --additional gokaiju
TOOLS=gomu bash bench/compare.sh --additional-rerun uuid
TOOLS=gomu bash bench/compare.sh --additional-rerun cobra
```

`--additional` accepts the same eight targets as the original comparison; no
target selects all eight. `TOOLS` selects a comma- or space-separated subset
of `gokaiju,avito,gomu,ooze`. Python 3 is required for process supervision and
monotonic timestamps. Preparation builds the pinned tools but runs no targets;
smoke uses a separate small fixture with killed and surviving mutations.

| Tool | Pin | Native workload / concurrency |
| --- | --- | --- |
| Avito go-mutesting | v2.3.1, `48d0401f00fbfb9502adc2c5138497ad8ccfafb9` | `arithmetic/base` and `expression/comparison`; serial, no native worker setting |
| Gomu | v0.3.0, `60d864a19333b8147bac82b20bfc86bf409a8331` | All native operators; `--workers 1` by default; first run uses `--incremental=false` |
| Ooze | `87c15dcb180492ba96f30278efc0146dd248f09b` | Native arithmetic, comparison and comparison-invert viruses; `Parallel()` and `-test.parallel 1` by default |

**These are not equal-work speedup comparisons.** Operator sets, discovery
rules and timeout semantics differ. gokaiju keeps its existing five families
and adaptive timeout; the new tools use a fixed 30-second test timeout.
`MUTANT_TIMEOUT` changes that setting. `INVOCATION_TIMEOUT` defaults to 1800
seconds and bounds the entire invocation; reaching it is incomplete work, not
a valid fast result. Timings retain load and wall/monotonic clock observations.
Invalid or sleep-affected runs must not support a speed claim.

Each tool receives only the selected package. Gomu's recursive discovery is
restricted with its supported `.gomuignore`, preserving existing rules and
recording the effective configuration. An out-of-package native result fails
the target. Ooze runs from a separate nested module in `bench/ooze`; no harness
or dependency is inserted into the target. It copies the repository using its
native implementation, filters mutation sources to the selected package and
executes that package's tests through `benchcmp external-test`.

The Ooze command wrapper records the actual source change, test output and
exit before returning the test's outcome. Its observation overhead is included
in Ooze's time. Native Avito/Ooze kills can include compilation failures or
timeouts; those are not evidence of successful test assertions. Ooze's native
verdict and independently observed execution status are recorded separately.

`benchcmp external-normalize` validates the original and replacement tokens,
AST operator kind and source position before emitting a mutation in the
existing five-family report format. Other mutations remain in the native
report and normalization metadata with exclusion reasons; they are not erased
from workload counts. Duplicate and conflicting identities remain visible.
`benchcmp compare` then checks the exact mapped intersection and arbitrates
disputed KILLED/LIVED verdicts with real `go test` executions.

Results use new directories under `bench/work/additional/results/<UTC-unique>/`,
with invocation-owned source clones under `bench/work/additional/src/`.
They do not overwrite previous `bench/work/results/` or archived results.
Evidence includes tool pins and hashes, commands, restricted environment,
times, exits, native reports, normalized reports, exclusions, source restoration
checks and process cleanup. The final exit reflects native, normalization and
comparison failures; a skipped comparison is not agreement.

Gomu reruns restore the same `.gomu_history.json` seed before each invocation.
The two scenarios are an unchanged tree and the same meaning-preserving,
uncommitted one-line edits used by `--rerun`. In v0.3.0, incremental selection
uses `git diff BASE HEAD`, which excludes working-tree edits. A successful
exit without a report is retained as a selection skip, never synthesized into
a cached verdict report or treated as a completed mutation measurement.

### Resource-limited execution

Earlier attempts hit resource limits. Incomplete runs affected by those limits
are excluded from the published speed comparisons.
The additional runner now defaults to one worker, `GOMAXPROCS=2`, build
parallelism `-p=1`, and child nice increment 10. Workers and GOMAXPROCS cannot
exceed 2. These settings differ from the historical 8-worker benchmarks;
do not combine the timings or silently relabel old results.

Each invocation creates a fresh `gokaiju-additional-*` directory under the
resolved OS `/tmp`, with its own `gocache` and `tmp` children. It overrides
`GOCACHE`, `TMPDIR` and `GOTMPDIR`, ignores inherited temporary-directory
placement, and rejects `go.mod`/`go.work` ancestors. Putting temporary fixtures
inside a checkout would change Go module discovery, so runtime storage must
remain outside the repository. The shared build cache and `GOMODCACHE` are
not deleted. The dedicated runtime is removed only after owned process
termination is confirmed; source clones, logs and reports remain.
`safety.json` records its absolute path, settings, samples and cleanup outcome.

Admission checks run before subprocesses. During execution, disk space, load
and memory pressure are sampled every second; runtime size is sampled at
command boundaries and every five seconds:

| Check | Default |
| --- | --- |
| Free disk on source/result/runtime filesystems | At least 8 GiB |
| Dedicated runtime logical file size | Starting free space on its filesystem minus the free-disk reserve and a 512 MiB sampling margin |
| One-minute system load | At most the logical CPU count |
| macOS memory pressure level | Normal (`1`) |
| Linux available memory | At least 20% of total |

The runtime budget is set once before launching any subprocess. If no budget
remains, the run does not start. Later increases in free space do not enlarge
the budget; the separate free-disk check remains active throughout the run.

A failed sensor or exceeded limit stops the entire invocation and its owned
children; it does not continue to the next tool. `BENCH_MIN_FREE_GIB`,
`BENCH_MAX_RUNTIME_GIB`, `BENCH_MAX_LOAD1` and
`BENCH_MIN_MEM_AVAILABLE_FRACTION` can only tighten these limits.
Even below the stop threshold, peak load above half the logical CPU count
marks a timing unsuitable for speed claims. This is a sampled guard, **not**
a hard quota or sandbox; short spikes and other applications' resource usage
cannot be prevented by this runner.

The guard tests use injected sensor failures and real harmless child processes,
not actual memory/disk exhaustion:

```sh
python3 -m unittest discover -s bench -p test_additional_safety.py
BENCH_MIN_FREE_GIB=9999 bash bench/compare.sh --additional --smoke
```

The second command is expected to exit nonzero before tool builds. Only after
these checks and a real one-worker smoke pass should target measurements run.

For resource-limited two-worker measurements, run each repetition in a fresh
invocation. For example, the three sandbox rounds rotate tool order:

```sh
TOOLS=gokaiju,avito,ooze RUNS=1 WORKERS=2 bash bench/compare.sh --additional gokaiju/sandbox
TOOLS=avito,ooze,gokaiju RUNS=1 WORKERS=2 bash bench/compare.sh --additional gokaiju/sandbox
TOOLS=ooze,gokaiju,avito RUNS=1 WORKERS=2 bash bench/compare.sh --additional gokaiju/sandbox
```

This still gives three observations per tool, while reclaiming the dedicated
cache/temp directory between rounds. Preparation and baseline warmup occur in
each invocation; mutant build artifacts do not carry across rounds. Keep this
series separate from three rounds sharing one cache and from one-worker data.
Wall times include the sampled guard's overhead. A resource-aborted round is
incomplete evidence, not a fast result; do not increase the safety limits just
to complete it.

### Runs used in the README and their verdict check

The Avito and Ooze columns of the README first-run table come from the runs
listed in [readme-first-runs](results/2026-11-28-apple-m2-additional/readme-first-runs/).
Ooze used 8 workers through its native `-test.parallel=8`. Those runs and the
ten Avito remeasurements used separate drivers, not `--additional`; the other
14 Avito timings came from `--additional` runs. The published records contain
the per-run summaries and verdict audit, not the raw logs or original drivers.

Each run was compared with the gokaiju report of the same commit through
`benchcmp compare`, which arbitrates disputed KILLED/LIVED verdicts with
`go test`. Ooze's native log prints only surviving
mutants, so `benchcmp external-normalize -tool ooze-log` maps each survivor's
diff and infers the killed identities from the identity set an earlier Ooze
run generated for the same commit and package; it refuses the inference when
the survivor set or the counts in the log do not fit. Results are in
`readme-first-runs/verdicts/summary.json`.

Gomu is not in the README table: its Cobra series did not complete under the
resource limits, and v0.3.0's incremental mode ignores uncommitted edits. Its
recorded runs remain in the local evidence only.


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
- `gokaiju-cache`: full execution with `--cache --cache-dir`, from a clean-tree seed.
- `gokaiju-cache-diff`: `--cache --cache-dir --diff HEAD`, from a separate clean-tree diff seed.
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

gokaiju's full and diff cache modes are seeded separately, with the same binary,
workers and flags as the timed runs. Each seed has an uncached counterpart to
record first-run tracking cost and verdict differences. Every cache-enabled
invocation restores its original seed snapshot first; earlier timed runs do not
train later ones. The cache is outside the target clone. An empty seed caused by
bypass or an empty diff is retained as an empty seed, not reported as a hit.

`benchcmp cache-compare` compares the complete mutant identity set, every status
(including `TIMED OUT`), module and exit code against the corresponding uncached
run. Differences remain in JSON and affect the final benchmark status; no
arbitration or status normalization is used to hide them.


Each invocation writes a new `results/<target>/rerun/cache-<UTC>-XXXXXX/`
directory without replacing previous re-run evidence. It contains `env.txt`,
seed reports/logs/times, cache manifests before and after each cached run,
`<scenario>/times-<mode>.txt`, reports/logs, command/exit/timestamp records,
strict comparison JSON, `summary.txt`, and `failed-*` or `left-behind-*` files.
A nonzero exit, missing report or verdict difference is recorded as a failure.
The edit's diff is kept as `edit.diff`.

The first-run measurement wipes `results/<target>/`, so it also deletes
`rerun/`. Re-run results are only comparable within the same conditions
(`env.txt`). `gremlins unleash --diff` can mark mutants as SKIPPED: it can
skip changed lines when one hunk holds several separate edits, and it can
miss paths when run from a module root. The summary prints the observed
status counts. A run where every mutant is SKIPPED is not a measurement. No
tool flag is changed to avoid this. In a first try, `gremlins unleash --diff
HEAD` with no change did not skip anything: it ran all 123 uuid mutants.

### Independent packages

After building the benchmark tools, run this with an output directory that does
not exist yet:

```sh
bench/work/bin/benchcmp cache-packages \
  -gokaiju "$PWD/bench/work/bin/gokaiju" \
  -out /tmp/gokaiju-cache-packages -workers 2
```

This creates two independent packages, records uncached and initial-cache runs,
then checks that both packages hit without edits. After editing only package
`a`, it requires `a` to miss and `b` to hit and compares all verdicts with an
uncached run of the edited source. `summary.json` contains both the strict
comparisons and package assertions. Fixture sources, commands, logs, times and
seed states are saved under the output directory; the cache is outside the
fixture module.

### Full reruns on golang/geo with both result caches enabled

This comparison runs `./r1 ./s1` together, without a diff filter, on the
[pinned golang/geo revision](https://github.com/golang/geo/tree/5e8d6967632ac525710fe8003a87ca2614bca61e).
The two packages do not import each other. In the second scenario only
`s1/angle.go` changes: `val < 0` becomes `0 > val`. Both tools still inspect
both packages; an unchanged line is not counted as a cache hit.

On the measurement Mac, with the cache-capable development binary and
gomutants v0.7.3 in `bench/work/bin`, Go 1.25.7 and the target dependencies
already installed, use an unused output directory:

```sh
git clone https://github.com/golang/geo "$TMPDIR/geo-cache-pair"
git -C "$TMPDIR/geo-cache-pair" checkout --detach 5e8d6967632ac525710fe8003a87ca2614bca61e
out="$PWD/bench/work/results/geo-cache-pair-$(date +%Y%m%dT%H%M%S)"
caffeinate -i python3 bench/cache_pair.py "$TMPDIR/geo-cache-pair" "$out"
python3 bench/cache_pair_verify.py "$out"
```

Each tool starts each timed run from a copy of its own unedited seed.
The comparison uses one worker and a warm, private Go build cache. Compare
the three full reruns per scenario with that tool's cache-disabled report
on the **same source**. A matching mutation count alone is insufficient:
the identities, verdicts and exit code must agree. The verifier also checks
actual reuse, resource-guard evidence and sleep records before reporting a
timing as valid.

The paired run records two different load measures. Host one-minute load
average is diagnostic only. For the fairness cutoff, add the sampled macOS
`ps` CPU percentages of processes **outside** the runner's process tree;
100% represents one logical core. On the eight-core M2 the default limit is
400% external CPU. The benchmark, its Go children and its sampler do not
count toward that limit. Memory pressure, low disk space, temporary storage
growth and sleep remain separate checks.

`process-load.jsonl.gz` records the timestamp, trial label, PID, parent PID,
CPU and memory figures alongside host load. Snapshots can miss short-lived
processes; the highest CPU user at one instant does not explain a one-minute
load average by itself. Keep the raw trace under the ignored `bench/work/`
directory: process names can identify unrelated applications.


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
unchanged. The published metadata replaces personal paths, host names, and
private repository URLs with placeholders. The public repository has a fresh
history; the recorded development revisions are not public checkout references.
The target list in `targets.sh` uses the corresponding public source snapshot.
Raw traces are not included. Some excluded timings are listed for provenance.

## PR diff CI benchmark

`bench/ci-diff.sh` times a one-line `--diff HEAD` run, the shape of a small PR
check, against `go test -count=1` on the same package. It does not compare
other tools and does not write `bench/results/`.

```
bash bench/ci-diff.sh                  # cobra, uuid, and gokaiju/report
bash bench/ci-diff.sh cobra            # one of cobra, uuid, gokaiju
bash bench/ci-diff.sh uuid
bash bench/ci-diff.sh gokaiju
RUNS=3 WORKERS=2 bash bench/ci-diff.sh uuid
```

Pins come from `bench/targets.sh`. Each target is a fresh temporary clone at
that commit, outside this checkout (`/tmp`, deleted on exit). The pin is
fetched with `git fetch --depth 1` of that commit and nothing wider: a `file:`
URI of this repository when `git cat-file` already has the commit, otherwise
the pin URL. There is no second fetch. The developer checkout and git index
are not modified.

One inline comment, `// ci-diff`, is appended to a line whose operators are
killed in the published runs, so `--diff HEAD` selects those operators and no
others:

| CLI | Pin | Edited line |
| --- | --- | --- |
| `cobra` | `cobra` | `args.go:35` |
| `uuid` | `uuid` | `marshal.go:19` |
| `gokaiju` | `gokaiju/report` | `internal/report/report.go:104` |

Clone, the comment, building gokaiju from this tree, and one untimed
`go test -count=1` (module download) are setup. They are not in the medians.
Each of `RUNS` (default 3) then runs, on the edited tree:

```
go test -count=1 <package>
gokaiju --timings --diff HEAD --workers N -o report.json <package>
```

`WORKERS` defaults to 2. Target commands (`go test` and gokaiju on the clone)
run with `GOWORK=off` and `TARGET_GOTOOLCHAIN` (default `go1.25.7`). Target
`GOFLAGS` is fixed to `-count=1` so the workload stays comparable; inherited
`GOFLAGS` (including `go env -w` and flags such as `-run` or `-skip`) and Git
path variables are intentionally ignored. The gokaiju binary is built with the
host toolchain.

A selection of 0 mutants, more than 8, or any mutant not on the edited line
fails the target. Verdict drift is any coordinate (`file:line:column type`)
whose status is not the same in every run; it is printed and fails the run.

Raw logs (`baseline-runN.log`, `gokaiju-runN.stdout`, `gokaiju-runN.stderr`),
JSON reports, and `summary.txt` / `summary.json` are kept under
`bench/work/ci-diff/<UTC>/` (git-ignored). The summary gives per-run times and
medians of the baseline wall time, the gokaiju wall time, the ratio of those
medians (`median(gokaiju wall) / median(baseline wall)`, not the median of the
per-run ratios), and each `--timings` phase (`other`, `build`, `list`,
`suite`, `solo`, `mutants`, `total`). Setup and the gokaiju binary build are
labeled excluded. Exit 0
when every selected target passes, 1 on a failed command, a bad selection, or
drift, 2 on a bad command line.
