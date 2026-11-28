// Command gokaiju is a mutation testing tool for Go.
//
//	gokaiju [--workers N] [--timeout-coefficient X] [--diff REF] [-o report.json] <package>...
//	gokaiju --version
//
// It mutates the five gremlins operators, runs the tests of each package
// against every mutant and prints a summary to standard output. With -o it
// also writes a gremlins-compatible JSON report. The last line of the summary
// is "builds: <a> embedded + <b> fallback".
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

	"github.com/senna-lang/gokaiju/internal/pipeline"
	"github.com/senna-lang/gokaiju/internal/report"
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
	fs := flag.NewFlagSet("gokaiju", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: gokaiju [--workers N] [--timeout-coefficient X] [--diff REF] [-o report.json] <package>...")
		fmt.Fprintln(stderr, "       gokaiju --version")
		fs.PrintDefaults()
	}
	workers := fs.Int("workers", runtime.NumCPU(), "number of mutants run at the same time")
	coefficient := fs.Float64("timeout-coefficient", 10, "a mutant times out after 2s + this many times the measured time of the tests it runs")
	output := fs.String("o", "", "write the gremlins-compatible JSON report to this file")
	diff := fs.String("diff", "", "only mutate lines added or changed since this git reference (for example origin/main)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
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

	out, err := pipeline.Run(ctx, fs.Args(), pipeline.Options{Workers: *workers, TimeoutCoefficient: *coefficient, Diff: *diff})
	switch {
	case errors.Is(err, runner.ErrBaselineFails):
		fmt.Fprintf(stderr, "gokaiju: %v\n", err)
		return exitBaseline
	case ctx.Err() != nil:
		fmt.Fprintln(stderr, "gokaiju: interrupted")
		return exitError
	case err != nil:
		fmt.Fprintf(stderr, "gokaiju: %v\n", err)
		return exitError
	}

	if *output != "" {
		if err := out.Report.WriteFile(*output); err != nil {
			fmt.Fprintf(stderr, "gokaiju: write report: %v\n", err)
			return exitError
		}
	}
	if *diff != "" {
		chosen := 0
		for _, f := range out.Report.Files {
			chosen += len(f.Mutations)
		}
		fmt.Fprintf(stdout, "diff %s: %d of %d mutants\n", *diff, chosen, out.Found)
	}
	report.Summary(stdout, out.Report, out.EmbeddedBuilds, out.FallbackBuilds)
	return exitOK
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
