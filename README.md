# gokaiju

English | [日本語](README.ja.md)

gokaiju finds gaps in Go tests by checking whether they catch deliberate code changes. It speeds up mutation testing by compiling multiple mutants into one test binary and selecting tests based on coverage.

Four things make it fast:

- **One build.** Instead of building a test binary per mutant, gokaiju compiles all of them into one binary and switches between them at run time. Mutants inside constant expressions are embedded too, wherever that is possible.
- **Only the tests that matter.** A test that never reaches the mutated code is not run. A surviving mutant is confirmed on the tests that can matter, not on the whole suite.
- **Cheap copies.** Tests run in a copy of the module; copies are made with the file system's clone (reflink) and reused as long as they are left clean.
- **The test binary is run directly.** No `go test` is started per mutant.

**Using gokaiju:** [Choose what to scan](docs/workflow.md) · [Interpret a mutation report](docs/report.md) · [Diagnose a failed or empty scan](docs/troubleshooting.md).

Without a checkout, run `gokaiju docs list` to discover the guides included in your installed version, then `gokaiju docs show workflow` to read one offline.
To scan a package directory named `docs`, pass `./docs` instead of the reserved command name.

## What is mutation testing

Change one operator in the code (the changed version is a *mutant*) and see whether the tests notice. If a test fails, the change is detected (`KILLED`). If they all pass, nothing checks that spot (`LIVED`). It finds what coverage cannot: lines that are executed but never verified.

## Speed

**First-run** wall times on Apple M2 with Go 1.25.7, with no previous verdicts reused. Each package was measured three times; the table gives the median. gokaiju, gremlins and gomutants used 8 workers and the same five mutation operators.

| Target | gokaiju | [gremlins v0.6.0](https://github.com/go-gremlins/gremlins) | [gomutants v0.7.3](https://github.com/gomutants/gomutants) | [Avito go-mutesting v2.3.1](https://github.com/avito-tech/go-mutesting) | [Ooze `87c15dcb`](https://github.com/gtramontina/ooze) |
| --- | ---: | ---: | ---: | ---: | ---: |
| [spf13/cobra](https://github.com/spf13/cobra) | 6.9 s | 182.8 s (26.4×) | 126.6 s (18.3×) | 141.7 s (20.5×) | 160.4 s (23.2×) |
| [google/uuid](https://github.com/google/uuid) | 12.0 s | 43.4 s (3.6×) | 29.9 s (2.5×) | 114.6 s (9.6×) | 53.1 s (4.4×) |
| gokaiju (6 packages) | 129.8 s | 220.8 s (1.7×) | 176.1 s (1.4×) | 201.9 s (1.6×) | 282.7 s (2.2×) |

**Mutants generated per first run.** Each tool is timed on its own set of mutants, not just those shared by all five tools.

| Target | gokaiju | [gremlins](https://github.com/go-gremlins/gremlins) | [gomutants](https://github.com/gomutants/gomutants) | [Avito go-mutesting](https://github.com/avito-tech/go-mutesting) | [Ooze](https://github.com/gtramontina/ooze) |
| --- | ---: | ---: | ---: | ---: | ---: |
| [spf13/cobra](https://github.com/spf13/cobra) | 441 | 556 | 461 | 141 | 388 |
| [google/uuid](https://github.com/google/uuid) | 115 | 123 | 120 | 46 | 110 |
| gokaiju (6 packages) | 232 | 255 | 235 | 52 | 203 |

For gokaiju's six packages, the time is the sum of the six package medians and the count is the sum of their mutants. Across the eight individual targets before aggregation, median speedups against gremlins and gomutants were **2–2.6×, with a maximum of 26×**.

Ratios are the other tool's time divided by gokaiju's. For first runs, gomutants' result cache was disabled, all tools used `GOFLAGS=-count=1`, and gremlins used `--timeout-coefficient 10`. Go's build cache remained enabled.

gremlins was faster on `procgroup`: it marked a mutant as `NOT COVERED` and skipped it, while the test for that mutant takes 10 seconds to fail.

### Comparison with caching enabled

On [golang/geo](https://github.com/golang/geo/tree/5e8d6967632ac525710fe8003a87ca2614bca61e), both tools reran `r1` and `s1` together with result caching enabled (Apple M2, Go 1.25.7, one worker, no diff filter). Times are medians of three runs, each restored from the same pre-edit cache for that tool.

| Change | gokaiju | Reused / total | [gomutants v0.7.3](https://github.com/gomutants/gomutants) | Reused / total |
| --- | ---: | ---: | ---: | ---: |
| None | 0.81 s | 341 / 341 | 1.94 s | 350 / 369 |
| One line in `s1` | 4.62 s | 60 / 341 | 117.27 s | 62 / 369 |

After the edit, gokaiju reused `r1` and reran `s1`. All 12 timed runs matched their own tool's cache-disabled verdicts and exit code. [Individual runs and uncached baselines](bench/results/2026-11-30-apple-m2-cache-pair/accepted/summary.json)

### Are surviving mutants useful?

**About 70% of surviving mutants pointed to a test worth adding.** All 75 cobra and uuid mutants that gokaiju reported as `LIVED` in the first-run benchmarks were reviewed. For 52, a test of public API behavior passes on the original code and fails with that mutant applied directly. Counting mutants caught by the same added test once, that is 34 tests to add. Most of the rest were equivalent mutants that no test can catch. These are behaviors no existing test protected, not bugs in the libraries.

| Classification | Mutants |
| --- | ---: |
| Test gap | 52 (34 distinct) |
| Equivalent (no input changes the behavior) | 14 |
| Low value (e.g. diagnostics for misuse) | 8 |
| Unstable (clock-dependent) | 1 |

For example, no existing test checked that cobra's `RangeArgs(min, max)` accepts exactly `min` and `max` arguments, or that uuid's `NewV7` embeds the current time. [Reasons, added tests and run records](bench/results/2026-11-30-survivor-usefulness/)

### Verdict checks and benchmark details

All 788 gokaiju mutants from the first-run benchmarks were applied to the source individually and checked with `go test`: 0 mismatches were recorded in that measurement. In uuid, [changing the clock input changes the verdict for the same mutant](bench/results/2026-11-28-apple-m2-additional/uuid-single-mutant-clock/summary.json).

For mutants that Avito or Ooze also generated, the two tools gave the same KILLED/LIVED verdict as gokaiju in every timed run, except one clock-dependent uuid mutant on which `go test` itself both passed and failed. [Comparison of all 48 runs](bench/results/2026-11-28-apple-m2-additional/readme-first-runs/verdicts/summary.json)

See [bench/README.md](bench/README.md) for the methodology and reproduction steps. The first-run times and mutant counts come from these records:

- gokaiju, gremlins and gomutants: [Cobra and uuid](bench/results/2026-11-26-apple-m2), [gokaiju's six packages](bench/results/2026-11-27-apple-m2)
- [Avito go-mutesting and Ooze: individual runs and aggregation for all targets](bench/results/2026-11-28-apple-m2-additional/readme-first-runs/)

## Install

### Go install

```sh
go install github.com/senna-lang/gokaiju@latest
```

Needs Go 1.25 or later, on macOS or Linux. The `go` command must be on `PATH` when gokaiju runs: it builds the test binaries with it.

### Release binaries

Tagged releases publish binaries on [GitHub Releases](https://github.com/senna-lang/gokaiju/releases) for macOS (`darwin`) and Linux, on `amd64` and `arm64`. Download the matching `gokaiju_<version>_<os>_<arch>.tar.gz` and `checksums.txt`.

For example, for v0.2.0 on an Apple Silicon Mac:

```sh
shasum -a 256 gokaiju_0.2.0_darwin_arm64.tar.gz
```

Compare the output with the matching entry in `checksums.txt` before extracting:

```sh
tar -xzf gokaiju_0.2.0_darwin_arm64.tar.gz
./gokaiju --version
```

Move `gokaiju` to a directory on your `PATH`. Each archive includes the MIT license, third-party license notices, and both READMEs. Go 1.25 or later is still required at runtime to build the target's tests.

## Usage

```sh
gokaiju [--cache] [--cache-dir DIR] [--workers N] [--timeout-coefficient X] [--diff REF] [--timings] [-o report.json] <package>...
gokaiju --version
```

- `<package>` is a directory (`./internal/foo`, `./...`) or an import path. A directory that is a module of its own is read from inside that directory, so `./testdata/basic` works from the repository root.
- `--workers N`: mutants run at the same time. Default: the number of CPUs.
- `--timeout-coefficient X`: a mutant times out after 2 s plus `X` times the measured run time of the tests it runs. Default: 10.
- `-o report.json`: write a gremlins-compatible JSON report. Without it only the summary is printed.
- `--diff REF`: only the mutants on lines added or changed since the git reference `REF` (`origin/main`, for example). See "Only the lines you changed" below.
- `--cache`: reuse complete package results when the build, mutation plan, execution settings and tracked runtime inputs match.
- `--cache-dir DIR`: choose a cache root outside the target module; requires `--cache`.
- `--timings`: after a successful run, print phase timings and one execution-attempt line per package to standard error. The summary, the JSON report and the verdicts stay the same.

With `--timings`, that line is:

```
timings: other=0.010000s build=1.200000s list=0.050000s suite=0.300000s solo=0.800000s mutants=4.000000s total=6.360000s
```

Every key is always present. Values are non-overlapping wall time, summed across packages, in seconds with six decimal places. `build` is the embedded build, including retries. `list` is test listing. `suite` is the unmutated full suite. `solo` is tests profiled alone, counted as one parallel block. `mutants` is every mutant decision, including fallback builds and confirmation. `other` is the rest (loading packages, `--diff`, analysis, cache lookups and anything else outside those phases). `total` is the same interval as `elapsed_time` in the JSON report. Without `--timings` the line is not printed.

After that line, one row follows for each package that had selected mutants, in the order the run produced them:

```
timings package="example.com/pkg" mutants_wall=4.000000s first_runs=12 first_work=3.500000s confirm_runs=1 confirm_work=0.200000s retry_runs=0 retry_work=0.000000s check_runs=1 check_work=0.100000s fallback_builds=0 fallback_build_work=0.000000s
```

`mutants_wall` is that package's mutant-decision wall time. Each `*_work` value is the sum of elapsed attempts, sandbox time included, so it can exceed `mutants_wall` when attempts run in parallel. `first` is the first execution of each mutant. `confirm` is the second execution after a passing first run. `retry` follows an invalid subset. `check` is one real unmutated run. `fallback` is a separate build of a mutant that was not embedded. A cache hit is a row of zeros. A package with no selected mutants has no row. The phase line above is unchanged.

The summary goes to standard output; its last line tells how many test binaries were built:

```
builds: 1 embedded + 0 fallback
```

Exit status: `0` done; `1` usage error, internal error, a package or its tests that do not build, tests that pass under `go test` but fail in the binary gokaiju built with the mutants embedded (the message says so and quotes the failing output), or interruption (SIGINT/SIGTERM stop all child processes; no report is written); `2` the tests of a package already fail without any mutant (`baseline tests fail` on standard error; no report is written).

The source tree is never modified; binaries, overlays and the copies tests run in live in a temporary directory that is removed on exit. Make sure the temporary directory has room for `--workers` copies of the module.

### Only the lines you changed

```sh
gokaiju --diff origin/main ./...
```

With `--diff REF`, only the mutants on lines added or changed since the current branch left `REF` take part: what is committed, what is staged, what is only in the working tree, and new files git does not know yet.

- The other mutants are not compiled in, not run, and not in the summary or the report.
- A package without a mutant on a changed line is not built and its tests are not run.
- One line before the summary says how many were chosen (`diff origin/main: 3 of 441 mutants`).
- A chosen mutant gets the verdict it gets in a run of all mutants.

With one line of cobra changed (3 mutants) a run took 1.8 s; on the same machine all mutants take 6.3 s and `go test` alone 1.3 s.

Only lines are looked at. If your change (removing a test, say) makes a mutant on an unchanged line go undetected, `--diff` does not see it. Run everything from time to time.

### Package result cache

```sh
gokaiju --cache ./...
gokaiju --cache --diff origin/main ./...
```

Without `--cache`, gokaiju neither reads nor writes result-cache entries. With it, each package is still analyzed and its shared test binary is built. A hit skips test measurement and mutant execution, including fallback builds. Editing one package does not invalidate an independent package, unless they share a changed build or tracked runtime input.

The summary shows hit packages, reused mutants, and each package's hit/miss/bypass reason. Time and build counts describe this invocation, not the saved run. The gremlins-compatible JSON format is unchanged.

Entries live under `os.UserCacheDir()/gokaiju/results-v1/`; `--cache-dir DIR` uses `DIR/results-v1/`. A corrupt or unusable entry causes ordinary execution. A package is not saved if any decision-relevant attempt times out, exits abnormally, leaves its sandbox dirty, or has incomplete or unmappable inputs. A normal completed test failure can be cached; a nonzero exit alone is not enough.

**This is not a guarantee of the same verdict as a fresh run.** Tracking currently supports Go 1.25 and observes Go's test input log. It misses reads during initialization or outside `m.Run()` in `TestMain`, subprocess/syscall/CGo inputs, network state, time and randomness. Do not use the cache for tests that depend on those inputs or on temporary path names. Unsupported toolchain/build configurations, tracked ephemeral paths, and copy-induced directory or symlink metadata differences bypass caching rather than weakening the match.

## How it works

### One build: mutant schemata

gokaiju is built on **mutant schemata**: instead of making a new program for every mutant, put all mutants into one program and choose at run time which one is on (Untch, Offutt, Harrold, "Mutation Analysis Using Mutant Schemata", 1993). Go is a compiled language, so the number of builds goes straight into the run time.

**How.** An operator is replaced by a call to a function that does the same computation:

```go
// original
return a + b

// embedded (mutant 7: + becomes -)
return gokaijuAddSub(a, b, 7)

// generated by gokaiju
func gokaijuAddSub[T gokaijuNumber](a, b T, id int) T {
	if gokaijuOn(id) { // true only when GOKAIJU_MUTANT is 7
		return a - b
	}
	return a + b
}
```

The rewritten source reaches the compiler through `go test -overlay`, so your files are not changed. Run the resulting test binary with `GOKAIJU_MUTANT=7` and mutant 7 runs; run it without and the original program runs. The same functions record which places were reached, which is what the test selection uses.

**Compatibility with `go test`.** The embedded program must give the results the really changed source gives. For that:

- **Only forms that keep the meaning are embedded.** Operands are evaluated once, in the original order, and types stay what the type checker says. Forms that cannot be a run-time branch (inside a `const` declaration, an array length, a `case` label) or whose meaning could change get a build of their own, one mutant at a time.
- **A mutant that does not compile is `NOT VIABLE`.** What is a compile error in the really changed source (a constant division by zero, for example) is not counted as detected because it fails at run time.
- **The test binary is called the way `go test` calls it.** Same name, arguments, `PWD` and `PATH`, so tests that look at them behave the same.
- **Tests run in a copy of the module.** Parallel runs cannot break each other's files, and your source tree is never touched.

What still differs (optimisations, no `go vet`, and more) is listed under [Limits](#limits).

### The steps

For each package:

1. **Find mutants.** The source is type-checked and every place that can be changed gets a number.
2. **Embed.** All mutants become one test binary, as described above.
3. **Measure.** The whole suite runs once, then every test alone, which records which tests reach which place and how long each takes.
4. **Run.** For each mutant, only the tests that reach it run. If one fails, the mutant is `KILLED`. If they pass, the mutant is checked once more on every test that can matter (the whole suite when that is not known) before it is reported `LIVED`, so that tests depending on order or shared state are not missed.

The other three statuses: `NOT COVERED` when no test reaches the place, `TIMED OUT` when a run exceeds its time limit, `NOT VIABLE` when the mutant does not compile.

Details are in [docs/how-it-works.md](docs/how-it-works.md).

## Mutations

The five gremlins operators:

| Type | Replacements |
| --- | --- |
| `ARITHMETIC_BASE` | binary `+`→`-`, `-`→`+`, `*`→`/`, `/`→`*`, `%`→`*` |
| `CONDITIONALS_BOUNDARY` | `<`→`<=`, `<=`→`<`, `>`→`>=`, `>=`→`>` |
| `CONDITIONALS_NEGATION` | `==`→`!=`, `!=`→`==`, `<`→`>=`, `<=`→`>`, `>`→`<=`, `>=`→`<` |
| `INCREMENT_DECREMENT` | `++`→`--`, `--`→`++` |
| `INVERT_NEGATIVES` | unary `-x`→`+x` |

A binary `-` is only an `ARITHMETIC_BASE` mutant and a unary `-` only an `INVERT_NEGATIVES` mutant (gremlins reports both for `-`). Positions are those of the operator token.

## Report

The JSON has the shape of gremlins' report (`go_module`, `files[].mutations[].{type,status,line,column}`, `test_efficacy`, `mutations_coverage`, `mutants_*`, `elapsed_time`, `mutator_statistics`). `test_efficacy` is killed / (killed + lived); `mutations_coverage` is (killed + lived) / (killed + lived + not covered).

## Limits

- Only the five operators above.
- Only the tests of the package itself run against its mutants; tests of other packages that exercise it are not used.
- No HTML report. The opt-in package cache has the tracking limits described above.
- `--diff` chooses only mutants whose operator is on a changed line. A change that only removes lines, or only touches test files, chooses nothing. It needs git.
- macOS and Linux only (no Windows).
- All packages of one run must belong to one module.
- Cgo files (`import "C"`) are not mutated.
- Mutants exist only inside the test process. Code that a test builds with `go build` or `go run`, child processes that a test starts with a cleaned environment, and source files a test reads are not mutated; a mutant that only such a test could detect is `LIVED` (or `NOT COVERED`).
- The binary with the mutants embedded is not compiled identically to the binary `go test` builds: floating-point fusing (`x*y + z` on arm64), inlining and allocations can differ. A test that depends on that fails only in the instrumented binary, which gokaiju reports as described above (exit status 1).
- The test binary runs with `-test.v=test2json` (it is how gokaiju sees which test is running), so `testing.Verbose()` is true, which it is not under a plain `go test`; a test that behaves differently when verbose behaves differently here.
- A survivor is confirmed by the tests that can matter to its site ([details](docs/how-it-works.md)), not by the whole suite: a test that does not reach the site is not run, so a mutant that only breaks something such a test reads later is not detected, and the tests that are left out do not leave their state for the tests after them (a test that reaches the site only in the state a left-out test prepares may behave differently, and is judged in the confirmation by what it does without it: a set that fails without a mutant is not used and the whole suite decides).
- The vet checks that `go test` runs are not run (`-vet=off`). A mutant that a vet check would reject (for example `x != 1 || x != 2`) fails `go test` but is not counted as detected here.
- The embedded build passes its own `-gcflags` (it needs `-e`, and `-lang` for old modules), so a `-gcflags=...` in `GOFLAGS` is overridden for the package under test there; it still applies to the builds of fallback mutants.
- The `.git` directory at the module root is not looked at when deciding whether a copy was left dirty (it is copied, though). A test that changes the module's own repository (`git commit`, `git tag`) is not noticed, and its changes reach the next run that gets the same copy.
- Only the working directory is separated between parallel runs. A fixed port, a fixed name under `os.TempDir()`, and the target of an absolute symbolic link are shared by all runs. `runtime.Caller` returns the original source path, so a test that finds files with it reads and writes the original tree, shared by all runs.
- A mutant that fails the narrowed set of tests that reach it is `KILLED` even when, in the normal order of the whole suite, an earlier test's state hides the failure and `go test` would pass. The narrowed set passes without a mutant (that is checked); the order-dependence is what differs.
- Runs happen `--workers` at a time, so a test whose result depends on timing can give a different verdict than it gives alone. In google/uuid, the mutant `nano / nanoPerMilli` -> `*` in `getV7Time` fails `TestVersion7Monotonicity` in every one of 40 whole-suite runs done one at a time, and in 8 of 24 done eight at a time. `--workers 1` removes the difference.
- gokaiju stops a run by killing its process group. A process that a test started in a process group of its own is not in it and can outlive the run. Running gokaiju on gokaiju's own `internal/runner`, whose tests do exactly that, left two test binaries behind.

## Development

```sh
go build ./... && go vet ./... && go test -count=1 ./...
```

`-count=1` is required. The `go test` result cache can still hit when only production code changed, because a subprocess build is not a package dependency of the test.

`testdata/<name>/` are small modules of their own (so they are not part of `go test ./...` of this repository). Each documents, next to the code, why every mutant is detected or not, and `want.json` fixes the expected position, operator and status of each mutant. `e2e/e2e_test.go` builds the command and checks them.
