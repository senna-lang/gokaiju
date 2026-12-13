// Command gokaiju is a mutation testing tool for Go.
//
//	gokaiju [--cache] [--cache-dir DIR] [--workers N] [--timeout-coefficient X] [--diff REF] [--timings] [-o report.json] <package>...
//	gokaiju --version
//	gokaiju docs list
//	gokaiju docs show TOPIC
//
// It mutates the five gremlins operators, runs the tests of each package
// against every mutant and prints a summary to standard output. With -o it
// also writes a gremlins-compatible JSON report. The last line of the summary
// is "builds: <a> embedded + <b> fallback".
//
// With --timings a successful run also prints timings to standard error, and
// nothing else changes (stdout, the report and the verdicts included). The
// first line is unchanged:
//
//	timings: other=<s> build=<s> list=<s> suite=<s> solo=<s> mutants=<s> total=<s>
//
// Every value is seconds to six decimal places. total is the same interval as
// the report's elapsed time. other is what remains after build (the embedded
// build, retries included), list (test listing), suite (the unmutated full
// run), solo (tests profiled alone, one parallel block) and mutants (every
// decision, fallback builds and confirmation included).
//
// One further line follows for each package that had selected mutants:
//
//	timings package=<q> mutants_wall=<s> first_runs=<n> first_work=<s> confirm_runs=<n> confirm_work=<s> retry_runs=<n> retry_work=<s> check_runs=<n> check_work=<s> fallback_builds=<n> fallback_build_work=<s>
//
// work is the sum of elapsed attempts, sandbox included, and can exceed
// mutants_wall when attempts run in parallel. confirm is the second execution
// after a passing first run. retry follows an invalid subset. check is one
// real unmutated run. fallback is a separate build. A cache hit is zeros. A
// package with no selected mutants has no line.
//
// With --diff only the mutants on lines added or changed since the git
// reference REF take part; the line "diff REF: <n> of <m> mutants" comes before
// the summary, and the summary and the report cover those n only.
//
// Exit status: 0 on success; 1 for a usage error, an internal error or an
// interruption (SIGINT, SIGTERM; no report is written); 2 when the tests of a
// package already fail without any mutant (no report is written either).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/senna-lang/gokaiju/internal/pipeline"
	"github.com/senna-lang/gokaiju/internal/report"
	"github.com/senna-lang/gokaiju/internal/resultcache"
	"github.com/senna-lang/gokaiju/internal/runner"
)

const (
	exitOK       = 0
	exitError    = 1
	exitBaseline = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// pipeline.Run has removed its temporary files by the time run returns.
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is main without the process: it returns the exit status.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "docs" {
		return runDocs(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("gokaiju", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: gokaiju [--cache] [--cache-dir DIR] [--workers N] [--timeout-coefficient X] [--diff REF] [--timings] [-o report.json] <package>...")
		fmt.Fprintln(stderr, "       gokaiju --version")
		fmt.Fprintln(stderr, "       gokaiju docs list   (list offline guides)")
		fs.PrintDefaults()
	}
	workers := fs.Int("workers", runtime.NumCPU(), "number of mutants run at the same time")
	coefficient := fs.Float64("timeout-coefficient", 10, "a mutant times out after 2s + this many times the measured time of the tests it runs")
	output := fs.String("o", "", "write the gremlins-compatible JSON report to this file")
	diff := fs.String("diff", "", "only mutate lines added or changed since this git reference (for example origin/main)")
	timings := fs.Bool("timings", false, "print phase timings to standard error after a successful run")
	showVersion := fs.Bool("version", false, "print the version and exit")
	cache := fs.Bool("cache", false, "reuse complete package results with matching tracked inputs")
	cacheDir := fs.String("cache-dir", "", "cache root outside the target module (requires --cache)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	cacheDirSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "cache-dir" {
			cacheDirSet = true
		}
	})
	if cacheDirSet && !*cache {
		fmt.Fprintln(stderr, "gokaiju: --cache-dir requires --cache")
		return exitError
	}
	if *showVersion {
		fmt.Fprintln(stdout, "gokaiju", version())
		return exitOK
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "gokaiju: no package given")
		fs.Usage()
		return exitError
	}
	if *workers < 1 {
		fmt.Fprintf(stderr, "gokaiju: --workers must be at least 1, got %d\n", *workers)
		return exitError
	}
	if *coefficient <= 0 {
		fmt.Fprintf(stderr, "gokaiju: --timeout-coefficient must be positive, got %g\n", *coefficient)
		return exitError
	}

	opts := pipeline.Options{Workers: *workers, TimeoutCoefficient: *coefficient, Diff: *diff, Cache: *cache, CacheDir: *cacheDir, ReportPath: *output, AttemptTimings: *timings}
	cacheWarned := false
	opts.CacheWarning = func() {
		if !cacheWarned {
			cacheWarned = true
			fmt.Fprintln(stderr, "gokaiju: result cache unavailable; continuing without affected cache entries")
		}
	}
	if *cache {
		var identityErr error
		opts.Implementation, identityErr = resultcache.Implementation()
		if identityErr != nil {
			opts.Implementation = "unavailable"
			opts.CacheWarning()
		}
	}
	out, err := pipeline.Run(ctx, fs.Args(), opts)
	switch {
	case errors.Is(err, runner.ErrBaselineFails):
		fmt.Fprintf(stderr, "gokaiju: %v\n", err)
		fmt.Fprintln(stderr, "From the affected package directory, run `go test -count=1 .` to see the failure. For help, run `gokaiju docs show troubleshooting`.")
		return exitBaseline
	case ctx.Err() != nil:
		fmt.Fprintln(stderr, "gokaiju: interrupted")
		return exitError
	case err != nil:
		fmt.Fprintf(stderr, "gokaiju: %v\n", err)
		return exitError
	}

	if *diff != "" {
		chosen := 0
		for _, f := range out.Report.Files {
			chosen += len(f.Mutations)
		}
		fmt.Fprintf(stdout, "diff %s: %d of %d mutants\n", *diff, chosen, out.Found)
	}
	if *cache {
		fmt.Fprintf(stdout, "cache: %d hit packages, %d reused mutants\n", out.Cache.Hits, out.Cache.Reused)
		for _, p := range out.Cache.Packages {
			if p.Reason == "" {
				fmt.Fprintf(stdout, "cache %s: %s\n", p.Package, p.State)
			} else {
				fmt.Fprintf(stdout, "cache %s: %s (%s)\n", p.Package, p.State, p.Reason)
			}
		}
	}
	report.Summary(stdout, out.Report, out.EmbeddedBuilds, out.FallbackBuilds)
	if *timings {
		fmt.Fprintln(stderr, timingsLine(out.Timings))
		for _, row := range out.PackageTimings {
			fmt.Fprintln(stderr, packageTimingLine(row))
		}
	}
	return exitOK
}

// timingsLine is the single --timings line. Every key is always present, in
// seconds to six decimal places.
func timingsLine(t pipeline.Timings) string {
	return fmt.Sprintf("timings: other=%s build=%s list=%s suite=%s solo=%s mutants=%s total=%s",
		seconds(t.Other), seconds(t.Build), seconds(t.List), seconds(t.Suite), seconds(t.Solo), seconds(t.Mutants), seconds(t.Total))
}

func seconds(d time.Duration) string {
	return fmt.Sprintf("%.6fs", d.Seconds())
}

// packageTimingLine is one --timings row. The aggregate line stays timingsLine.
func packageTimingLine(p pipeline.PackageTiming) string {
	return fmt.Sprintf("timings package=%q mutants_wall=%s first_runs=%d first_work=%s confirm_runs=%d confirm_work=%s retry_runs=%d retry_work=%s check_runs=%d check_work=%s fallback_builds=%d fallback_build_work=%s",
		p.Package, seconds(p.MutantsWall),
		p.First.Runs, seconds(p.First.Work),
		p.Confirm.Runs, seconds(p.Confirm.Work),
		p.Retry.Runs, seconds(p.Retry.Work),
		p.Check.Runs, seconds(p.Check.Work),
		p.FallbackBuild.Runs, seconds(p.FallbackBuild.Work))
}

// version is the module version the binary was built from, as the go command
// recorded it: the tag for `go install ...@v0.1.0`, a pseudo-version for a
// build inside a checkout.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return versionOf(nil)
	}
	return versionOf(info)
}

// versionOf is version for the given build information; nil when the binary
// has none.
func versionOf(info *debug.BuildInfo) string {
	if info == nil || info.Main.Version == "" {
		return "(devel)"
	}
	return info.Main.Version
}
