package pipeline

// Responsibilities of this file: running the whole mutation test of the
// packages named on the command line and returning the report.
//
// For every package, in two phases:
//
//  1. prepare: analyse the package, build the test binary with every
//     embeddable mutant compiled in (a mutant whose embedded form does not
//     compile is moved to Fallback and the build is repeated), and measure the
//     tests without any mutant. A package whose tests already fail stops the
//     whole run before any mutant is executed. When the instrumented binary
//     fails, a binary built without any mutant decides whether the tests fail
//     by themselves (baseline failure) or only in the instrumented binary.
//  2. execute: run each mutant, Workers at a time. An Embedded mutant is the
//     shared binary with the mutant switched on; a Fallback mutant gets a
//     binary of its own, and a compile error there is NOT VIABLE. A mutant no
//     test reaches is NOT COVERED and is not executed (or built).
//
// With Options.Diff only the mutants on lines that differ from a git reference
// take part: the others are dropped right after the analysis, so they are not
// compiled in, run or reported, and a package without any is not built at all.
//
// Test binaries do not run in the source tree: every run borrows a copy of the
// whole module from a pool (package sandbox) and runs in the package directory
// of that copy, so that runs in parallel never share a directory. Binaries,
// overlays and the copies live in a temporary directory that is removed when
// Run returns; the source tree is never written to. When ctx is cancelled, every
// child process is stopped and Run returns ctx.Err() without a result.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/senna-lang/gokaiju/internal/gitdiff"
	"github.com/senna-lang/gokaiju/internal/gobuild"
	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/report"
	"github.com/senna-lang/gokaiju/internal/resultcache"
	"github.com/senna-lang/gokaiju/internal/runner"
	"github.com/senna-lang/gokaiju/internal/sandbox"
	"github.com/senna-lang/gokaiju/internal/schemata"
)

// Options tunes a run. The zero value means the defaults.
type Options struct {
	// Workers is the number of mutants executed (or built) at the same time.
	// Zero or less means runtime.NumCPU().
	Workers int
	// TimeoutCoefficient is runner.Options.TimeoutCoefficient.
	TimeoutCoefficient float64
	// Diff, when not empty, is a git reference: only the mutants on lines
	// added or changed since the current branch left it take part (see
	// gitdiff.Changed), uncommitted changes and untracked files included.
	Diff string
	// Cache opts into complete-package result reuse. CacheDir alone is invalid.
	Cache          bool
	CacheDir       string
	Implementation string
	// CacheWarning is called at most once for a storage/identity failure.
	CacheWarning func()
	// ReportPath, when nonempty, is written before cache candidates publish.
	// It is an output location, never part of the result fingerprint.
	ReportPath string
	// AttemptTimings opts into per-package attempt accounting on Outcome.
	// It does not change which mutants run, and it is not part of the cache
	// identity or the report.
	AttemptTimings bool
}

// Outcome is the result of a run.
type Outcome struct {
	Report report.Result
	// EmbeddedBuilds is the number of packages whose embedded build succeeded.
	EmbeddedBuilds int
	// FallbackBuilds is the number of mutants built one by one, whether the
	// build succeeded or not.
	FallbackBuilds int
	// EmbeddedBuildRuns is the number of times the embedded build was run,
	// the failed ones included: one per package unless the compiler rejected
	// the embedded form of some mutants.
	EmbeddedBuildRuns int
	// Sandbox is what the pool of copies of the module did: how many copies
	// were made and how long that took, how often a copy was compared with its
	// snapshot and how many were thrown away.
	Sandbox sandbox.Stats
	// Found is the number of mutants in the packages; with Options.Diff the
	// report has only those of them that lie on changed lines.
	Found int
	Cache CacheStats
	// Timings is the monotonic wall time of this run. Total is the duration
	// recorded as the report's elapsed time. The other fields are
	// non-overlapping totals summed across packages; Other is the residual
	// (load, diff, analysis, cache and everything else outside those phases).
	Timings Timings
	// PackageTimings is set only when AttemptTimings is set: one row per
	// package that had selected mutations, in package order. A cache hit is a
	// zero row. Packages with no selected mutations are omitted. These
	// durations are not added to Timings or the report.
	PackageTimings []PackageTiming
}

// PackageTiming is one selected package's mutant-execution accounting.
// MutantsWall is the same execution-block wall delta added to Timings.Mutants
// for that package, or zero on a cache hit.
type PackageTiming struct {
	Package       string
	MutantsWall   time.Duration
	First         runner.AttemptStat
	Confirm       runner.AttemptStat
	Retry         runner.AttemptStat
	Check         runner.AttemptStat
	FallbackBuild runner.AttemptStat
}

// Timings is monotonic, non-overlapping wall time. Build is the embedded
// build, retries included. List is test listing. Suite is the unmutated full
// suite. Solo is individual test profiling, one parallel block per package.
// Mutants is every mutant decision, fallback builds and confirmation included.
type Timings struct {
	Other   time.Duration
	Build   time.Duration
	List    time.Duration
	Suite   time.Duration
	Solo    time.Duration
	Mutants time.Duration
	Total   time.Duration
}

type CacheStats struct {
	Hits     int
	Reused   int
	Packages []CachePackage
}

type CachePackage struct {
	Package string
	State   string
	Reason  string
}

// Run mutation-tests the packages matched by patterns (see resolvePatterns).
// An error wrapping runner.ErrBaselineFails means the tests of a package fail
// without any mutant. On success, Outcome.Timings.Total is the same duration
// passed to report.Build as the elapsed time.
func Run(ctx context.Context, patterns []string, opts Options) (*Outcome, error) {
	start := time.Now()
	if opts.Workers <= 0 {
		opts.Workers = runtime.NumCPU()
	}
	if opts.TimeoutCoefficient <= 0 {
		opts.TimeoutCoefficient = 10
	}
	if opts.CacheDir != "" && !opts.Cache {
		return nil, errors.New("--cache-dir requires --cache")
	}

	tmp, err := os.MkdirTemp("", "gokaiju-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	// Every go command and test process below puts its scratch space here, so
	// that what a stopped one cannot remove goes with tmp.
	restoreEnv, err := useGoTmpDir(filepath.Join(tmp, "gotmp"))
	if err != nil {
		return nil, err
	}
	defer restoreEnv()

	pkgs, err := loadPackages(patterns)
	if err != nil {
		return nil, err
	}

	goRoot, err := goRootOf(ctx, pkgs[0].ModuleDir)
	if err != nil {
		return nil, err
	}
	phases := &runner.MeasureTimes{}
	run := &runState{
		opts:   opts,
		runner: runner.Options{Workers: opts.Workers, TimeoutCoefficient: opts.TimeoutCoefficient, GoRoot: goRoot, MeasureTimes: phases},
		// All packages belong to one module (see loadPackages).
		pool:   sandbox.NewPool(pkgs[0].ModuleDir, filepath.Join(tmp, "sandbox"), opts.Workers),
		phases: phases,
	}
	defer run.pool.Close()
	if opts.Cache {
		root, e := resultcache.ResolveRoot(opts.CacheDir, pkgs[0].ModuleDir)
		if errors.Is(e, resultcache.ErrInsideModule) {
			return nil, e
		}
		if e != nil {
			run.warnCache()
			run.cacheUnavailable = "cache root unavailable"
		} else {
			run.cache = &resultcache.Store{Root: root}
		}
		if run.opts.Implementation == "" {
			run.opts.Implementation, e = resultcache.Implementation()
			if e != nil {
				run.warnCache()
			}
		}
	}
	if opts.Diff != "" {
		run.changed, err = gitdiff.Changed(ctx, pkgs[0].ModuleDir, opts.Diff)
		if err != nil {
			return nil, fmt.Errorf("--diff %s: %w", opts.Diff, err)
		}
	}

	var prepared []*preparedPackage
	for i, pkg := range pkgs {
		pp, err := run.prepare(ctx, pkg, filepath.Join(tmp, fmt.Sprintf("pkg%d", i)))
		if err != nil {
			return nil, fmt.Errorf("package %s: %w", pkg.ImportPath, err)
		}
		prepared = append(prepared, pp)
	}

	var mutants []*mutant.Mutant
	for _, pp := range prepared {
		if err := run.execute(ctx, pp); err != nil {
			return nil, fmt.Errorf("package %s: %w", pp.pkg.ImportPath, err)
		}
		mutants = append(mutants, pp.plan.Mutants...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Same instant the report records. Phase clocks already stopped, so Other
	// is the residual of this interval.
	elapsed := time.Since(start)
	result := report.Build(pkgs[0].Module, pkgs[0].ModuleDir, mutants, elapsed)
	if opts.ReportPath != "" {
		if err := result.WriteFile(opts.ReportPath); err != nil {
			return nil, fmt.Errorf("write report: %w", err)
		}
	}
	cacheStats := run.publish(ctx, prepared)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return &Outcome{
		Report:            result,
		EmbeddedBuilds:    int(run.embeddedBuilds.Load()),
		FallbackBuilds:    int(run.fallbackBuilds.Load()),
		EmbeddedBuildRuns: int(run.embeddedRuns.Load()),
		Sandbox:           run.pool.Stats(),
		Found:             run.found,
		Cache:             cacheStats,
		Timings:           phaseTimings(elapsed, run.buildTime, run.phases, run.mutantsTime),
		PackageTimings:    packageTimings(prepared),
	}, nil
}

// packageTimings reads the recorders attached while preparing. A package
// without one had no selected mutations and is omitted. Cache hits keep a
// recorder but never enter the execution block, so the row is zero.
func packageTimings(prepared []*preparedPackage) []PackageTiming {
	var rows []PackageTiming
	for _, pp := range prepared {
		if pp.attempts == nil {
			continue
		}
		rows = append(rows, PackageTiming{
			Package:       pp.pkg.ImportPath,
			MutantsWall:   pp.mutantsWall,
			First:         pp.attempts.First(),
			Confirm:       pp.attempts.Confirm(),
			Retry:         pp.attempts.Retry(),
			Check:         pp.attempts.Check(),
			FallbackBuild: pp.attempts.Fallback(),
		})
	}
	return rows
}

// phaseTimings builds the non-overlapping totals. other is the residual of
// total, which is the report's elapsed time, not a separately stopped clock.
func phaseTimings(total time.Duration, build time.Duration, phases *runner.MeasureTimes, mutants time.Duration) Timings {
	return Timings{
		Other:   total - build - phases.List - phases.Suite - phases.Solo - mutants,
		Build:   build,
		List:    phases.List,
		Suite:   phases.Suite,
		Solo:    phases.Solo,
		Mutants: mutants,
		Total:   total,
	}
}

// useGoTmpDir makes dir and sets GOTMPDIR to it, replacing a value the user
// set: the directory must be one that gokaiju removes. Every child process
// (go list, go test -c, the test binaries and the go commands they start)
// inherits it. A go command that is killed cannot remove the working directory
// it makes in GOTMPDIR (go-build*), and would leave it in the system's
// temporary directory for good. TMPDIR is left alone, so that the tests see the
// environment `go test` would give them. The returned function restores the
// variable.
func useGoTmpDir(dir string) (restore func(), err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	old, had := os.LookupEnv("GOTMPDIR")
	if err := os.Setenv("GOTMPDIR", dir); err != nil {
		return nil, err
	}
	return func() {
		if had {
			os.Setenv("GOTMPDIR", old)
		} else {
			os.Unsetenv("GOTMPDIR")
		}
	}, nil
}

// goRootOf asks the go command, from the module directory, which GOROOT it
// builds the module with. Tests are run with that toolchain's bin directory
// first in PATH, as `go test` does.
func goRootOf(ctx context.Context, moduleDir string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	cmd.Dir = moduleDir
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("go env GOROOT: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// runState is what the phases of one Run share.
type runState struct {
	opts   Options
	runner runner.Options
	// pool lends the copies of the module that test binaries run in; it lends
	// at most Workers at once.
	pool *sandbox.Pool
	// changed is the set of lines Options.Diff chose; nil without it.
	changed *gitdiff.Lines
	// found counts the mutants of the packages prepared so far, before changed
	// chose among them.
	found int

	embeddedBuilds   atomic.Int64
	fallbackBuilds   atomic.Int64
	embeddedRuns     atomic.Int64
	cache            *resultcache.Store
	cacheWarned      bool
	cacheUnavailable string
	// phases is also runner.Options.MeasureTimes. buildTime and mutantsTime
	// are written only on the goroutine that runs prepare and execute.
	phases      *runner.MeasureTimes
	buildTime   time.Duration
	mutantsTime time.Duration
}

// preparedPackage is a package ready for its mutants to be executed.
type preparedPackage struct {
	pkg  *schemata.Package
	plan *schemata.Plan
	// workDir holds the per-mutant build directories.
	workDir string
	// bin and prof are set only when the package has tests and mutants to run.
	bin        runner.Binary
	prof       *runner.Profile
	cacheHit   bool
	identity   resultcache.Identity
	inputs     *resultcache.Collector
	cacheState CachePackage
	// attempts is non-nil when AttemptTimings is set and the package has
	// selected mutants, including a package whose mutants are all rejected.
	// mutantsWall is the execution-block delta, zero on a cache hit.
	attempts    *runner.AttemptRecorder
	mutantsWall time.Duration
}

// runnable reports whether the package has a test binary to run mutants with.
func (pp *preparedPackage) runnable() bool { return pp.prof != nil }

func (r *runState) prepare(ctx context.Context, pkg *schemata.Package, workDir string) (*preparedPackage, error) {
	plan, err := schemata.Analyze(pkg)
	if err != nil {
		return nil, err
	}
	r.found += len(plan.Mutants)
	if r.changed != nil {
		plan.Keep(func(m *mutant.Mutant) bool {
			rel, err := filepath.Rel(pkg.ModuleDir, m.File)
			return err == nil && r.changed.Has(filepath.ToSlash(rel), m.Line)
		})
	}
	pp := &preparedPackage{pkg: pkg, plan: plan, workDir: workDir, cacheState: CachePackage{Package: pkg.ImportPath, State: "bypass", Reason: "no runnable mutations"}}
	// Attach before the hasWork return: a plan of only rejected mutants is
	// selected and must still appear as a package row, without a build.
	if r.opts.AttemptTimings && len(plan.Mutants) > 0 {
		pp.attempts = &runner.AttemptRecorder{}
	}
	if !hasWork(plan) {
		return pp, nil
	}

	buildAt := time.Now()
	binPath, err := r.buildEmbedded(ctx, plan, workDir)
	if err != nil {
		return nil, err
	}
	// The whole call, including a retry after mutants move to Fallback.
	r.buildTime += time.Since(buildAt)
	if binPath == "" {
		// No test files: nothing can reach any mutant.
		pp.cacheState.Reason = "no test binary"
		return pp, nil
	}
	r.embeddedBuilds.Add(1)

	bin, err := r.binary(pkg, binPath)
	if err != nil {
		return nil, err
	}
	bin.MarksTests = plan.MarksTests()
	pp.bin = bin
	if r.cache != nil {
		if r.lookup(ctx, pp) {
			return pp, nil
		}
		if pp.inputs != nil {
			bin.Inputs = pp.inputs
			pp.bin = bin
		}
	}
	prof, err := runner.Measure(ctx, bin, r.runner)
	if err != nil {
		var failed *runner.BaselineError
		if errors.As(err, &failed) {
			return nil, r.tellBaselineFailures(ctx, pkg, workDir, failed, pp.inputs)
		}
		return nil, err
	}
	pp.bin, pp.prof = bin, prof
	return pp, nil
}

// binaryPath returns where to build the test binary of pkg below dir: a
// directory of its own, so that binaries never collide, with the file name
// `go test` would give it (see testBinaryName).
func binaryPath(dir string, pkg *schemata.Package) (string, error) {
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return "", err
	}
	return filepath.Join(bin, testBinaryName(pkg.ImportPath)), nil
}

// siteOf is where m is in the terms of the reach records: its own site if it
// is embedded, the probe of its function if it is built on its own and has
// one. A mutant that is built on its own outside any function has no site:
// the zero Site, which makes the confirmation of a survivor run the whole
// suite.
func siteOf(m *mutant.Mutant) runner.Site {
	switch {
	case m.Mode == mutant.Embedded:
		return runner.MutantSite(m.ID)
	case m.Probe != 0:
		return runner.ProbeSite(m.Probe)
	default:
		return runner.Site{}
	}
}

// binary describes a test binary of pkg and where it runs.
func (r *runState) binary(pkg *schemata.Package, path string) (runner.Binary, error) {
	rel, err := filepath.Rel(pkg.ModuleDir, pkg.Dir)
	if err != nil {
		return runner.Binary{}, err
	}
	return runner.Binary{Path: path, Pool: r.pool, Rel: rel}, nil
}

// hasWork reports whether the plan has a mutant that is not already decided.
func hasWork(plan *schemata.Plan) bool {
	for _, m := range plan.Mutants {
		if m.Mode != mutant.Rejected {
			return true
		}
	}
	return false
}

// buildEmbedded builds the test binary with all Embedded mutants compiled in.
// Mutants whose embedded form the compiler rejects are moved to Fallback and
// the build is repeated; each round moves at least one mutant (see
// moveToFallback), so the loop ends. The compiler is told to report every
// error (-e, it stops after ten otherwise), so that one failed round is
// normally enough. It returns "" for a package without tests.
func (r *runState) buildEmbedded(ctx context.Context, plan *schemata.Plan, workDir string) (string, error) {
	out, err := binaryPath(workDir, plan.Pkg)
	if err != nil {
		return "", err
	}
	flags := append(slices.Clone(plan.CompilerFlags()), "-e")
	for {
		r.embeddedRuns.Add(1)
		overlay, err := plan.Schemata()
		if err != nil {
			return "", err
		}
		res, err := gobuild.TestBinary(ctx, plan.Pkg.Dir, overlay, flags, filepath.Join(workDir, "embedded"), out)
		if err != nil {
			return "", err
		}
		if len(res.Errors) == 0 {
			return res.Binary, nil
		}
		err = moveToFallback(plan, res.Errors)
		var unexplained *unexplainedError
		if errors.As(err, &unexplained) {
			return "", r.explainBuildFailure(ctx, plan.Pkg, workDir, unexplained)
		}
		if err != nil {
			return "", err
		}
	}
}

// buildWithoutMutants builds the test binary of pkg as `go test` would: no
// overlay, no compiler flags. It is the reference the embedded build is
// compared with when that one fails. It lives below workDir in a directory of
// its own, next to the embedded build's.
func buildWithoutMutants(ctx context.Context, pkg *schemata.Package, workDir string) (gobuild.Result, error) {
	plain := filepath.Join(workDir, "plain")
	out, err := binaryPath(plain, pkg)
	if err != nil {
		return gobuild.Result{}, err
	}
	return gobuild.TestBinary(ctx, pkg.Dir, nil, nil, plain, out)
}

// explainBuildFailure is called when the embedded build fails at places that
// belong to no mutant. Most likely the package's own files (its tests, say) do
// not compile, which is the user's to fix and is reported as that; only when
// the package builds fine without any embedding is it an error of gokaiju.
func (r *runState) explainBuildFailure(ctx context.Context, pkg *schemata.Package, workDir string, unexplained *unexplainedError) error {
	res, err := buildWithoutMutants(ctx, pkg, workDir)
	if err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("the package or its tests do not build:\n%s", formatCompileErrors(res.Errors))
	}
	return fmt.Errorf("internal error: the embedded build failed outside any mutant, although the package builds without the embedding:\n%s", unexplained)
}

// tellBaselineFailures is called when the tests fail in the instrumented
// binary. The embedding can change what a test sees (floating-point fusing,
// inlining, allocations), so the failure is not necessarily the user's: the
// suite is run once more in a binary built without any mutant. If it fails
// there too, the baseline fails (returned as is, exit status 2). If it
// passes, the tests are fine and the instrumented binary is what fails.
func (r *runState) tellBaselineFailures(ctx context.Context, pkg *schemata.Package, workDir string, failed *runner.BaselineError, inputs *resultcache.Collector) error {
	res, err := buildWithoutMutants(ctx, pkg, workDir)
	if err != nil {
		return err
	}
	if len(res.Errors) > 0 || res.Binary == "" {
		return failed // cannot tell; the failure stands
	}
	bin, err := r.binary(pkg, res.Binary)
	if err != nil {
		return err
	}
	bin.Inputs = inputs
	switch err := runner.Baseline(ctx, bin, r.runner); {
	case err == nil:
		detail := failed.Output
		if failed.Limit > 0 {
			detail = fmt.Sprintf("the run exceeded its time limit of %s", failed.Limit)
		}
		return fmt.Errorf("the tests pass, but they fail in the test binary gokaiju built with the mutants embedded (a test that depends on how the code is compiled, such as floating-point fusing, inlining or allocation counts); %s failed:\n%s", failed.What, detail)
	case errors.Is(err, runner.ErrBaselineFails):
		return failed
	default:
		return err
	}
}

// execute decides every mutant of pp that is not decided yet.
func (r *runState) execute(parent context.Context, pp *preparedPackage) error {
	if pp.cacheHit {
		return nil
	}
	// One parallel block per package: fallback builds and confirmation runs
	// are inside it, so their wall time is not added again.
	decideAt := time.Now()
	defer func() {
		d := time.Since(decideAt)
		r.mutantsTime += d
		pp.mutantsWall = d
	}()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		slots    = make(chan struct{}, r.opts.Workers)
	)
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
	}

	for _, m := range pp.plan.Mutants {
		if m.Mode == mutant.Rejected {
			continue
		}
		if !pp.runnable() {
			m.Status = mutant.NotCovered
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			status, err := r.decide(ctx, pp, m)
			if err != nil {
				fail(err)
				return
			}
			m.Status = status
		}()
	}
	wg.Wait()

	// A cancelled parent wins over the errors it caused in the children.
	if err := parent.Err(); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	return firstErr
}

// decide returns the verdict of one mutant. The error is for failures of the
// tool itself, not of the mutant.
func (r *runState) decide(ctx context.Context, pp *preparedPackage, m *mutant.Mutant) (mutant.Status, error) {
	tests, reached := route(m, pp.prof)
	if !reached {
		return mutant.NotCovered, nil
	}
	if m.Mode == mutant.Embedded {
		return r.test(ctx, pp.bin, m.ID, siteOf(m), tests, pp.prof, pp.attempts)
	}

	dir, err := os.MkdirTemp(pp.workDir, fmt.Sprintf("mutant%d-", m.ID))
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	overlay, err := pp.plan.Single(m)
	if err != nil {
		return "", err
	}
	r.fallbackBuilds.Add(1)
	out, err := binaryPath(dir, pp.pkg)
	if err != nil {
		return "", err
	}
	var buildAt time.Time
	if pp.attempts != nil {
		buildAt = time.Now()
	}
	res, err := gobuild.TestBinary(ctx, pp.pkg.Dir, overlay, nil, dir, out)
	if pp.attempts != nil {
		pp.attempts.AddFallback(time.Since(buildAt))
	}
	if err != nil {
		return "", fmt.Errorf("build mutant %d (%s:%d:%d): %w", m.ID, m.File, m.Line, m.Column, err)
	}
	if len(res.Errors) > 0 {
		return mutant.NotViable, nil
	}
	if res.Binary == "" {
		return "", fmt.Errorf("build mutant %d (%s:%d:%d): no test binary was produced", m.ID, m.File, m.Line, m.Column)
	}
	bin, err := r.binary(pp.pkg, res.Binary)
	if err != nil {
		return "", err
	}
	bin.Inputs = pp.inputs
	return r.test(ctx, bin, 0, siteOf(m), tests, pp.prof, pp.attempts)
}

// test runs one binary and discards the verdict of a cancelled run, which the
// runner reports as TimedOut.
func (r *runState) test(ctx context.Context, bin runner.Binary, activeID int, site runner.Site, tests []string, prof *runner.Profile, attempts *runner.AttemptRecorder) (mutant.Status, error) {
	opts := r.runner
	opts.Attempts = attempts
	status, err := runner.Test(ctx, bin, activeID, site, tests, prof, opts)
	if cerr := ctx.Err(); cerr != nil {
		return "", cerr
	}
	return status, err
}
