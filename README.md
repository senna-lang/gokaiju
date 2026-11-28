# gokaiju

English | [日本語](README.ja.md)

gokaiju is a mutation testing tool for Go, optimized for speed. Benchmarks against gremlins and gomutants show median speedups of **2–2.6×, with a maximum of 26×**. Across cobra, google/uuid, and gokaiju itself, all 788 mutant verdicts matched `go test` runs on the modified source.

Four things make it fast:

- **One build.** Instead of building a test binary per mutant, gokaiju compiles all of them into one binary and switches between them at run time. Mutants inside constant expressions are embedded too, wherever that is possible.
- **Only the tests that matter.** A test that never reaches the mutated code is not run. A surviving mutant is confirmed on the tests that can matter, not on the whole suite.
- **Cheap copies.** Tests run in a copy of the module; copies are made with the file system's clone (reflink) and reused as long as they are left clean.
- **The test binary is run directly.** No `go test` is started per mutant.

## What is mutation testing

Change one operator in the code (the changed version is a *mutant*) and see whether the tests notice. If a test fails, the change is detected (`KILLED`). If they all pass, nothing checks that spot (`LIVED`). It finds what coverage cannot: lines that are executed but never verified.

## Speed

**First-run** timings, with no previous verdicts to reuse. Measured on Apple M2 with Go 1.25.7, 8 workers, and the same five mutation operators for every tool. Each timing is the median of 3 runs.

| Target | Mutants | gokaiju | gremlins v0.6.0 | gomutants v0.7.3 |
| --- | ---: | ---: | ---: | ---: |
| [spf13/cobra](https://github.com/spf13/cobra) | 441 | 6.9 s | 182.8 s (26.4×) | 126.6 s (18.3×) |
| [google/uuid](https://github.com/google/uuid) | 115 | 12.0 s | 43.4 s (3.6×) | 29.9 s (2.5×) |
| gokaiju (6 packages) | 232 | 129.8 s | 220.8 s (1.7×) | 176.1 s (1.4×) |

The gokaiju row sums the medians from six separately measured packages. The median speedups in the introduction use the eight individual targets, before aggregation.

Ratios are the other tool's time divided by gokaiju's. For first runs, gomutants' result cache was disabled, all tools used `GOFLAGS=-count=1`, and gremlins used `--timeout-coefficient 10`. Go's build cache remained enabled.

gremlins was faster on `procgroup`: it marked a mutant as `NOT COVERED` and skipped it, while the test for that mutant takes 10 seconds to fail.

### Comparison with caching enabled

gomutants' result cache was enabled and restored to the same populated state before each run. **gokaiju's result cache is WIP; the gokaiju timings below are without result caching.** Times are in seconds.

| Scope / change | Target | gokaiju | gremlins | gomutants |
| --- | --- | ---: | ---: | ---: |
| Full / unchanged | uuid | 10.4 | 38.7 | 3.9 |
| Full / unchanged | cobra | 7.2 | 168.5 | 4.2 |
| Changed lines / one-line edit | uuid | 2.4 | 1.9 | 4.5 |
| Changed lines / one-line edit | cobra | 2.7 | 3.4 | 8.8 |

**On unchanged code, gomutants finished faster than gokaiju in full-package runs.** Changed-line runs used `--diff HEAD` for gokaiju and gremlins, and `-changed-since HEAD` for gomutants. The edits preserved behavior and selected 1 mutant in uuid and 2 in cobra.

### Verdict checks and benchmark details

All 788 mutants from the first-run benchmarks were applied to the source individually and checked with `go test`: 0 mismatches. One uuid mutant has clock-dependent results that vary between runs. Verdicts in the cache-enabled comparison were not independently rechecked.

See [bench/README.md](bench/README.md) for the methodology and reproduction steps. Target commits, raw data, and verdict investigations:

- [First-run benchmarks: cobra and uuid](bench/results/2026-11-26-apple-m2) (2026-11-26)
- [First-run benchmarks: gokaiju itself](bench/results/2026-11-27-apple-m2) (2026-11-27)
- [Comparison with caching enabled](bench/results/2026-11-27-apple-m2-rerun) (2026-11-27–28)

## Install

### Go install

```sh
go install github.com/senna-lang/gokaiju@latest
```

Needs Go 1.25 or later, on macOS or Linux. The `go` command must be on `PATH` when gokaiju runs: it builds the test binaries with it.

### Release binaries

Tagged releases publish binaries on [GitHub Releases](https://github.com/senna-lang/gokaiju/releases) for macOS (`darwin`) and Linux, on `amd64` and `arm64`. Download the matching `gokaiju_<version>_<os>_<arch>.tar.gz` and `checksums.txt`.

For example, for v0.1.0 on an Apple Silicon Mac:

```sh
shasum -a 256 gokaiju_0.1.0_darwin_arm64.tar.gz
```

Compare the output with the matching entry in `checksums.txt` before extracting:

```sh
tar -xzf gokaiju_0.1.0_darwin_arm64.tar.gz
./gokaiju --version
```

Move `gokaiju` to a directory on your `PATH`. Each archive includes the MIT license, third-party license notices, and both READMEs. Go 1.25 or later is still required at runtime to build the target's tests.

## Usage

```sh
gokaiju [--workers N] [--timeout-coefficient X] [--diff REF] [-o report.json] <package>...
gokaiju --version
```

- `<package>` is a directory (`./internal/foo`, `./...`) or an import path. A directory that is a module of its own is read from inside that directory, so `./testdata/basic` works from the repository root.
- `--workers N`: mutants run at the same time. Default: the number of CPUs.
- `--timeout-coefficient X`: a mutant times out after 2 s plus `X` times the measured run time of the tests it runs. Default: 10.
- `-o report.json`: write a gremlins-compatible JSON report. Without it only the summary is printed.
- `--diff REF`: only the mutants on lines added or changed since the git reference `REF` (`origin/main`, for example). See "Only the lines you changed" below.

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
- **Every mutant was checked against the real thing.** For all 441 mutants of cobra the verdict is the one `go test` gives on the really changed source. For uuid it is for 114 of 115; the remaining one is a mutant whose result depends on the clock (see [Speed](#speed)).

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
- No result cache, no HTML report.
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
go build ./... && go vet ./... && go test ./...
```

`testdata/<name>/` are small modules of their own (so they are not part of `go test ./...` of this repository). Each documents, next to the code, why every mutant is detected or not, and `want.json` fixes the expected position, operator and status of each mutant. `e2e_test.go` builds the command and checks them.
