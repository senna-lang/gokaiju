//go:build darwin || linux

// Package runner executes an instrumented test binary and turns its exit
// status into mutant verdicts.
//
// It has two jobs:
//
//   - Measure runs the binary without a mutant and records which tests reach
//     which mutation sites (and reach probes) and how long each takes. The
//     full suite runs once in its normal order (a failure is
//     ErrBaselineFails); then every test runs alone, Options.Workers at a
//     time. A test that fails or times out alone is left out of the table
//     because its reach cannot be trusted; the full run still counts for
//     "was this site reached at all".
//   - Test runs the binary with one mutant active and reports Killed, Lived or
//     TimedOut. A run narrowed to the tests that reach the mutant is only
//     trusted when it ends in a failure that the same tests do not produce
//     without a mutant (a set can fail by itself: it leaves out the tests in
//     between that the normal order has). A survivor is run again against the
//     whole suite before it is reported as Lived. A run is also stopped, and
//     timed out, when a top-level test runs for longer than the limit formula
//     gives for its time alone (see events.go); a test that has no time alone
//     (it fails alone) and the time outside tests are only covered by the
//     limit of the whole run.
//
// The binary is invoked as
//
//	<bin> -test.paniconexit0 -test.v=test2json -test.timeout=10m0s -test.failfast=true [-test.run=^(A|B)$]
//
// which is the form and order in which `go test -json -failfast` calls a test
// binary (listing is -test.list=.*). `go test` without -json passes no
// -test.v, or -test.v=true; -test.v=test2json makes the binary print marked
// event lines that tell which test is running (see events.go), and makes
// testing.Verbose() true. Every argument is one -name or -name=value word and
// no value stands alone: code that reads os.Args[1:] sees what it sees under
// `go test`, apart from -test.v. The environment is the caller's plus what `go
// test` adds: PWD is the working directory and the toolchain's GOROOT/bin comes
// first in PATH; mutant.EnvActive and, when reach is wanted, mutant.EnvCover
// are set.
//
// Every run happens in a copy of the module that it has to itself (see package
// sandbox), with the package directory inside the copy as the working
// directory: tests that write to their working directory cannot disturb runs
// in other copies. A run hands its copy on, passing or failing, only if nothing
// in it changed since the copy was made: what a run leaves behind (a crash or
// os.Exit skips the tests' cleanup, a test may keep a cache or a golden file)
// must not reach the next one. A run that was stopped never hands its copy on.
//
// Every run gets a private cover file that is deleted after it is read. The
// time limit of a run is TimeoutMin + TimeoutCoefficient * (measured time of
// the tests it runs), and a run that exceeds it is killed together with its
// whole process group.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/resultcache"
	"github.com/senna-lang/gokaiju/internal/sandbox"
)

// Binary is an instrumented test binary and where to run it.
type Binary struct {
	// Path is the test binary.
	Path string
	// Pool lends the copies of the module the binary runs in. At most
	// Pool's limit of runs are in flight at once, whatever Options.Workers is.
	Pool *sandbox.Pool
	// Rel is the package directory relative to the module directory. A run's
	// working directory is Rel inside the copy it was lent.
	Rel string
	// MarksTests says that the binary writes a test line to the cover file when
	// each top-level test starts (see mutant.EnvCover and testreach.go), which
	// lets Measure learn the reach of each test in the run of the whole suite.
	MarksTests bool
	// Inputs is nil unless opt-in result caching is collecting this package.
	Inputs *resultcache.Collector
}

// Options tunes execution. The zero value means the defaults.
type Options struct {
	// Workers is the number of tests Measure runs alone at the same time.
	// Zero or less means runtime.NumCPU().
	Workers int
	// TimeoutCoefficient multiplies the measured time of the tests a run
	// executes. Zero or less means 10.
	TimeoutCoefficient float64
	// TimeoutMin is added to every limit. Zero or less means 2 seconds.
	TimeoutMin time.Duration
	// GoRoot is the GOROOT of the toolchain the tests are built with. Its bin
	// directory goes first in the PATH of every run, as `go test` does, so a
	// test that starts `go` starts that one. Empty leaves PATH alone.
	GoRoot string
	// MeasureTimes, when non-nil, is updated by a successful Measure with the
	// monotonic wall time of listing, of the unmutated suite, and of the solo
	// block (one parallel wait, not the sum of the tests). Test and Baseline
	// do not touch it: confirmation runs belong to the caller's execution block.
	MeasureTimes *MeasureTimes
	// Attempts, when non-nil, records mutant test processes and the unmutated
	// subset checks Test actually runs. Nil does no accounting: attempt does
	// not read the clock. Measure, Baseline, listing and solo runs do not
	// record. One recorder per package; it is safe for concurrent Test calls.
	Attempts *AttemptRecorder
}

// MeasureTimes sums Measure's phase wall times across sequential calls.
// It is not safe for concurrent Measure calls.
type MeasureTimes struct {
	List  time.Duration
	Suite time.Duration
	Solo  time.Duration
}

func (t *MeasureTimes) add(list, suite, solo time.Duration) {
	if t == nil {
		return
	}
	t.List += list
	t.Suite += suite
	t.Solo += solo
}

const (
	defaultTimeoutCoefficient = 10
	defaultTimeoutMin         = 2 * time.Second
	// baselineTimeout bounds the unmutated runs whose duration is not known
	// yet: listing tests and the first full run. It is go test's default.
	baselineTimeout = 10 * time.Minute
	// maxTestOutputInError bounds the output of a test run quoted in a
	// baseline failure.
	maxTestOutputInError = 4000
)

func (o Options) withDefaults() Options {
	if o.Workers <= 0 {
		o.Workers = runtime.NumCPU()
	}
	if o.TimeoutCoefficient <= 0 {
		o.TimeoutCoefficient = defaultTimeoutCoefficient
	}
	if o.TimeoutMin <= 0 {
		o.TimeoutMin = defaultTimeoutMin
	}
	return o
}

// limit is the time allowed for tests that take d without a mutant.
func (o Options) limit(d time.Duration) time.Duration {
	return o.TimeoutMin + time.Duration(o.TimeoutCoefficient*float64(d))
}

// ErrBaselineFails is returned (wrapped) by Measure and Baseline when the
// tests do not pass without any mutant.
var ErrBaselineFails = errors.New("baseline tests fail")

// BaselineError is the error of an unmutated run that did not pass. It wraps
// ErrBaselineFails.
type BaselineError struct {
	// What was being run: "listing tests" or "running the suite".
	What string
	// Output is the tail of the output of the failed run.
	Output string
	// Limit is set, and Output empty, when the run exceeded its time limit.
	Limit time.Duration
}

func (e *BaselineError) Error() string {
	if e.Limit > 0 {
		return fmt.Sprintf("%v: %s took longer than %s", ErrBaselineFails, e.What, e.Limit)
	}
	return fmt.Sprintf("%v: %s failed:\n%s", ErrBaselineFails, e.What, e.Output)
}

func (e *BaselineError) Unwrap() error { return ErrBaselineFails }

// reach is the set of mutation sites and probes a run reached.
type reach struct {
	mutants map[int]struct{}
	probes  map[int]struct{}
}

// Profile is what Measure learned about the tests without any mutant.
type Profile struct {
	// bin is the binary that was measured. Narrowed sets of tests are checked
	// against it without a mutant, also when a mutant runs in another binary.
	bin Binary
	// names are the tests the binary lists, in order; listed is their number.
	names  []string
	listed int
	// tr is the reach of each test in the run of the whole suite, nil when it
	// is not known (see buildTestReach).
	tr *testReach
	// tests are the tests that pass alone, in the binary's listing order.
	tests []string
	// times is the measured duration of each test in tests, run alone.
	times map[string]time.Duration
	// suiteTimes is how long each test took in the run of the whole suite,
	// where the state earlier tests left can make it slower than alone.
	suiteTimes map[string]time.Duration
	// fullTime and full describe the one run of the whole suite.
	fullTime time.Duration
	full     reach
	// mutantTests and probeTests map an ID to the tests (in order) whose
	// solo run reached it.
	mutantTests map[int][]string
	probeTests  map[int][]string

	// checks remembers, per set of tests, whether the set passes without a
	// mutant (see holds).
	mu     sync.Mutex
	checks map[string]*setCheck
}

// Tests returns the tests that passed alone and are therefore in the table.
func (p *Profile) Tests() []string { return slices.Clone(p.tests) }

// Route returns the tests whose solo run reached mutation site mutantID, and
// whether the site was reached at all. A site counts as reached if the full
// run or any solo run reached it. It is reached with no test to name when the
// only runs that reached it were not trustworthy alone (for example a test
// that depends on an earlier one): then tests is nil and covered is true.
func (p *Profile) Route(mutantID int) (tests []string, covered bool) {
	return route(p.mutantTests[mutantID], p.full.mutants, mutantID)
}

// RouteProbe is Route for the reach probe probeID.
func (p *Profile) RouteProbe(probeID int) (tests []string, covered bool) {
	return route(p.probeTests[probeID], p.full.probes, probeID)
}

func route(tests []string, full map[int]struct{}, id int) ([]string, bool) {
	_, inFull := full[id]
	return slices.Clone(tests), inFull || len(tests) > 0
}

// Measure runs the whole suite once in its normal order, then every test
// alone. It returns an error wrapping ErrBaselineFails when the suite does not
// pass, and ctx.Err() when ctx is cancelled.
func Measure(ctx context.Context, bin Binary, opts Options) (*Profile, error) {
	opts = opts.withDefaults()

	listAt := time.Now()
	listing, err := execute(ctx, bin, request{
		args:    []string{"-test.list=.*"},
		limit:   baselineTimeout,
		capture: captureAll, // the names are parsed out of it: all of it
		goRoot:  opts.GoRoot,
	})
	if err != nil {
		return nil, err
	}
	if err := baselineError(ctx, "listing tests", listing, baselineTimeout); err != nil {
		return nil, err
	}
	names := parseList(listing.text)
	listTook := time.Since(listAt)

	ran := newRanTests()
	suiteAt := time.Now()
	full, err := execute(ctx, bin, request{
		args:    runArgs(nil),
		limit:   baselineTimeout,
		cover:   true,
		capture: captureTail, // quoted in the error if the suite fails
		goRoot:  opts.GoRoot,
		onLine:  ran.handleLine,
	})
	if err != nil {
		return nil, err
	}
	if err := baselineError(ctx, "running the suite", full, baselineTimeout); err != nil {
		return nil, err
	}
	suiteTook := time.Since(suiteAt)

	singleLimit := opts.limit(full.elapsed)
	soloAt := time.Now()
	solo := make([]result, len(names))
	soloOK := make([]bool, len(names))
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		slots    = make(chan struct{}, opts.Workers)
	)
	for i, name := range names {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			r, err := execute(ctx, bin, request{
				args:   runArgs([]string{name}),
				limit:  singleLimit,
				cover:  true,
				goRoot: opts.GoRoot,
			})
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("running %s alone: %w", name, err)
				}
				mu.Unlock()
				return
			}
			solo[i] = r
			soloOK[i] = r.outcome == exitedZero
		}()
	}
	wg.Wait()
	soloTook := time.Since(soloAt)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if firstErr != nil {
		return nil, firstErr
	}

	p := &Profile{
		bin:         bin,
		names:       names,
		listed:      len(names),
		tr:          buildTestReach(bin.MarksTests, names, ran, full.cover),
		times:       make(map[string]time.Duration),
		suiteTimes:  ran.took,
		fullTime:    full.elapsed,
		full:        full.reach,
		mutantTests: make(map[int][]string),
		probeTests:  make(map[int][]string),
	}
	for i, name := range names {
		if !soloOK[i] {
			continue
		}
		p.tests = append(p.tests, name)
		p.times[name] = solo[i].elapsed
		for id := range solo[i].reach.mutants {
			p.mutantTests[id] = append(p.mutantTests[id], name)
		}
		for id := range solo[i].reach.probes {
			p.probeTests[id] = append(p.probeTests[id], name)
		}
	}
	opts.MeasureTimes.add(listTook, suiteTook, soloTook)
	return p, nil
}

// baselineError turns an unmutated run that did not pass into an error that
// wraps ErrBaselineFails (or ctx.Err() if the run was cancelled).
func baselineError(ctx context.Context, what string, r result, limit time.Duration) error {
	switch r.outcome {
	case exitedZero:
		return nil
	case canceled:
		return ctx.Err()
	case timedOut:
		return &BaselineError{What: what, Limit: limit}
	default:
		return &BaselineError{What: what, Output: r.tail}
	}
}

var testName = regexp.MustCompile(`^(Test|Example|Fuzz)\S*$`)

// parseList extracts test, example and fuzz names from `-test.list` output.
func parseList(out string) []string {
	var names []string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if testName.MatchString(line) {
			names = append(names, line)
		}
	}
	return names
}

// runArgs builds the arguments of a run of tests, or of the whole suite when
// tests is empty.
func runArgs(tests []string) []string {
	args := []string{"-test.paniconexit0", "-test.v=test2json", "-test.timeout=10m0s", "-test.failfast=true"}
	if len(tests) == 0 {
		return args
	}
	quoted := make([]string, len(tests))
	for i, t := range tests {
		quoted[i] = regexp.QuoteMeta(t)
	}
	return append(args, "-test.run=^("+strings.Join(quoted, "|")+")$")
}

// Baseline runs the whole suite of bin once, without any gokaiju environment
// variable, and returns an error wrapping ErrBaselineFails (a *BaselineError)
// when it does not pass. It is for a binary built without any mutant, to tell
// a suite that fails by itself from one that fails only in the instrumented
// binary.
func Baseline(ctx context.Context, bin Binary, opts Options) error {
	opts = opts.withDefaults()
	r, err := execute(ctx, bin, request{
		args:    runArgs(nil),
		limit:   baselineTimeout,
		capture: captureTail,
		plain:   true,
		goRoot:  opts.GoRoot,
	})
	if err != nil {
		return err
	}
	return baselineError(ctx, "running the suite", r, baselineTimeout)
}

// Test runs the binary with mutant activeID active (0 for a binary that has
// the mutant compiled in) and returns Killed, Lived or TimedOut. site is where
// the mutant is, in the terms of the reach records (the zero Site if unknown).
//
// With tests == nil (or empty) the whole suite runs. Otherwise only tests run
// first, unless they are all the tests there are. A failure of the narrowed
// run counts as a verdict only if the same tests pass without a mutant (see
// Profile.holds); otherwise the whole suite runs. When the narrowed run passes
// the mutant is a survivor and is confirmed: by the tests that can matter to
// its site if the run of the whole suite told which those are (see
// Profile.confirmSet), otherwise by the whole suite. If ctx is cancelled the
// run is stopped and TimedOut is returned; callers must check ctx.Err() and
// discard the verdict.
//
// The error is for a run that could not take place at all (no copy of the
// module could be made, the binary could not be started). No verdict is
// guessed for it: counting it as Killed would report a mutant nobody detected.
//
// Built with -tags=fastestprobe, a proper multi-test narrowed set may be
// screened by its fastest measured test before this decision (see
// screenFastest). The default build does not, and the decision is unchanged.
func Test(ctx context.Context, bin Binary, activeID int, site Site, tests []string, prof *Profile, opts Options) (mutant.Status, error) {
	return decide(ctx, bin, activeID, site, tests, prof, opts, fastestProbe)
}

// decide is Test. fastest is the experiment switch: the default build passes
// the compile-time constant fastestProbe, which is false, and probe tests pass
// true without turning that constant on.
func decide(ctx context.Context, bin Binary, activeID int, site Site, tests []string, prof *Profile, opts Options, fastest bool) (mutant.Status, error) {
	opts = opts.withDefaults()
	if prof == nil {
		prof = &Profile{}
	}
	// kind is the bucket of the next mutant process. It is read when run is
	// called, which is always on this goroutine, so it needs no lock.
	kind := kindFirst
	run := func(set []string) (outcome, error) {
		args, limit := runArgs(set), opts.limit(prof.fullTime)
		if len(set) > 0 {
			limit = opts.limit(prof.timeOf(set))
		}
		return attempt(ctx, bin, activeID, args, limit, prof, opts, kind)
	}
	// narrowed runs set and says whether its result is the verdict: a pass is
	// not (it survives), a failure is if the set passes without a mutant.
	narrowed := func(set []string) (status mutant.Status, final bool, err error) {
		out, err := run(set)
		if err != nil {
			return "", false, err
		}
		switch out {
		case canceled:
			return mutant.TimedOut, true, nil
		case exitedNonZero, timedOut:
			holds, err := prof.holds(ctx, set, opts)
			if err != nil {
				return "", false, err
			}
			return verdict(out), holds, nil
		}
		return mutant.Lived, false, nil
	}

	if tests = prof.worthNarrowing(tests); len(tests) > 0 {
		// Default builds pass fastest false, so this does not run and does not
		// drop tests from the set the decision below uses.
		if fastest {
			if status, done, err := screenFastest(ctx, bin, activeID, tests, prof, opts); err != nil || done {
				return status, err
			}
		}
		status, final, err := narrowed(tests)
		if err != nil || final {
			return status, err
		}
		if status != mutant.Lived {
			// The narrowed set failed by itself: the whole suite decides.
			kind = kindRetry
			return wholeSuite(run)
		}
		// A survivor. The tests that can matter to its site confirm it.
		if confirm := prof.confirmSet(site); confirm != nil {
			if slices.Equal(confirm, tests) {
				return mutant.Lived, nil // the same tests: already run
			}
			kind = kindConfirm
			status, final, err := narrowed(confirm)
			if err != nil || final || status == mutant.Lived {
				return status, err
			}
			// The confirmation set failed by itself too.
			kind = kindRetry
			return wholeSuite(run)
		}
		// No narrowed confirmation set: the whole suite confirms the survivor.
		kind = kindConfirm
	}
	return wholeSuite(run)
}

// screenFastest runs the fastest measured test in tests once, as one narrowed
// mutant attempt under the same timeout and sandbox as any other, in the
// kindFirst bucket. It runs only for a multi-test set whose every name was
// measured alone. worthNarrowing has already refused a set that is the whole
// suite; a single test and a set with a missing time are refused here.
//
// A normal nonzero exit is Killed and the decision stops. holds is not asked,
// so an order-sensitive target can be killed here and lived by the full set.
// A pass or a timeout is not a verdict: the caller runs tests unchanged.
// Cancellation stops with TimedOut, as a cancelled narrowed run does. An error
// from the attempt is returned as it is.
func screenFastest(ctx context.Context, bin Binary, activeID int, tests []string, prof *Profile, opts Options) (mutant.Status, bool, error) {
	name, ok := fastestMeasured(tests, prof.times)
	if !ok {
		return "", false, nil
	}
	// Same limit a narrowed run of this one test would get.
	limit := opts.limit(prof.timeOf([]string{name}))
	out, err := attempt(ctx, bin, activeID, runArgs([]string{name}), limit, prof, opts, kindFirst)
	if err != nil {
		return "", false, err
	}
	switch out {
	case canceled:
		return mutant.TimedOut, true, nil
	case exitedNonZero:
		return mutant.Killed, true, nil
	default:
		// exitedZero and timedOut: not a decision. tests is not rewritten.
		return "", false, nil
	}
}

// fastestMeasured is the name in tests with the smallest solo time. An equal
// time keeps the earlier name, which is listing order when tests came from a
// route. It reports false unless tests has two or more names and every one of
// them is in times (it passed alone and was measured). It does not sort or
// write tests or times.
func fastestMeasured(tests []string, times map[string]time.Duration) (string, bool) {
	if len(tests) < 2 {
		return "", false
	}
	best := tests[0]
	bestTime, ok := times[best]
	if !ok {
		return "", false
	}
	for _, name := range tests[1:] {
		d, measured := times[name]
		if !measured {
			return "", false
		}
		if d < bestTime {
			best, bestTime = name, d
		}
	}
	return best, true
}

// wholeSuite runs the whole suite and returns its verdict.
func wholeSuite(run func([]string) (outcome, error)) (mutant.Status, error) {
	out, err := run(nil)
	if err != nil {
		return "", err
	}
	return verdict(out), nil
}

// verdict is the status of a run that is final.
func verdict(o outcome) mutant.Status {
	switch o {
	case exitedZero:
		return mutant.Lived
	case exitedNonZero:
		return mutant.Killed
	default:
		return mutant.TimedOut
	}
}

// attempt runs once and returns how the run ended.
func attempt(ctx context.Context, bin Binary, active int, args []string, limit time.Duration, prof *Profile, opts Options, kind attemptKind) (outcome, error) {
	req := request{args: args, active: active, limit: limit, goRoot: opts.GoRoot, testLimits: prof.testLimits(opts)}
	if opts.Attempts == nil {
		r, err := execute(ctx, bin, req)
		return r.outcome, err
	}
	start := time.Now()
	r, err := execute(ctx, bin, req)
	opts.Attempts.add(kind, time.Since(start))
	return r.outcome, err
}

// testLimits gives the time a top-level test may run in a mutant run before
// the run is stopped: the limit formula on the longer of the test's measured
// times, alone and in the run of the whole suite. A test that was not measured
// alone (it fails alone) has none: only the limit of the whole run applies to
// it.
func (p *Profile) testLimits(opts Options) func(string) (time.Duration, bool) {
	return func(test string) (time.Duration, bool) {
		d, ok := p.times[test]
		if !ok {
			return 0, false
		}
		return opts.limit(max(d, p.suiteTimes[test])), true
	}
}

// timeOf is the measured time of running tests one after the other; a test
// that was not measured counts as the whole suite.
func (p *Profile) timeOf(tests []string) time.Duration {
	var sum time.Duration
	for _, name := range tests {
		if d, ok := p.times[name]; ok {
			sum += d
		} else {
			sum += p.fullTime
		}
	}
	return sum
}

// worthNarrowing returns tests, or nil when running them first would only
// repeat the whole suite: they are every test the binary lists, and every one
// of them passed alone.
func (p *Profile) worthNarrowing(tests []string) []string {
	if p.listed > 0 && len(p.tests) == p.listed && len(tests) >= p.listed {
		return nil
	}
	return tests
}

// setCheck is the answer to "does this set of tests pass without a mutant".
type setCheck struct {
	done chan struct{}
	ok   bool
	err  error
}

// holds reports whether the tests, run together and in listing order as
// `-test.run` runs them, pass without a mutant in the measured binary. A set
// can fail without a mutant although each test passes alone and the whole
// suite passes: it leaves out the tests in between that the normal order has
// (TestA sets a variable, TestC resets it, TestB needs it reset; TestA and
// TestB alone fail). A narrowed failure is only a detection when it does not
// happen without a mutant. A set that times out without a mutant does not hold
// either. The answer is remembered per set; mutants asking for the same set at
// the same time wait for one run.
func (p *Profile) holds(ctx context.Context, tests []string, opts Options) (bool, error) {
	if p.bin.Pool == nil {
		return false, errors.New("runner: the profile was not made by Measure, a set of tests cannot be checked")
	}
	if _, measured := p.times[tests[0]]; len(tests) == 1 && measured {
		// Measure ran this test alone without a mutant and it passed (a test
		// that fails alone is not in the table): that is this check.
		return true, nil
	}
	key := strings.Join(tests, "\x00")

	p.mu.Lock()
	if p.checks == nil {
		p.checks = make(map[string]*setCheck)
	}
	c, known := p.checks[key]
	if !known {
		c = &setCheck{done: make(chan struct{})}
		p.checks[key] = c
	}
	p.mu.Unlock()

	if known {
		select {
		case <-c.done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return c.ok, c.err
	}

	out, err := attempt(ctx, p.bin, 0, runArgs(tests), opts.limit(p.timeOf(tests)), p, opts, kindCheck)
	c.ok, c.err = out == exitedZero, err
	if err == nil && out == canceled {
		c.err = ctx.Err()
	}
	if c.err != nil {
		// Do not remember a check that did not finish.
		p.mu.Lock()
		delete(p.checks, key)
		p.mu.Unlock()
	}
	close(c.done)
	return c.ok, c.err
}

// capture is how much of the output of a run execute keeps.
type capture int

const (
	// captureNone discards the output.
	captureNone capture = iota
	// captureTail keeps the last maxTestOutputInError bytes, as the text to
	// quote in an error message (result.tail). It must not be parsed: the
	// start of the output is missing.
	captureTail
	// captureAll keeps everything (result.text), for output that is parsed.
	// result.tail is set as well.
	captureAll
)

// request describes one run for execute.
type request struct {
	args   []string
	active int
	limit  time.Duration
	// cover records the reach of the run in a private cover file.
	cover bool
	// capture says how much of the output of the run to keep.
	capture capture
	// plain leaves the gokaiju variables out of the environment: the binary
	// has no mutants and must not behave as if it had.
	plain bool
	// goRoot is Options.GoRoot.
	goRoot string
	// testLimits is invocation.testLimits.
	testLimits func(test string) (time.Duration, bool)
	// onLine, if not nil, is called with each line the binary writes to its
	// standard output.
	onLine func(line []byte)
}

// result is what execute learned from one run.
type result struct {
	outcome outcome
	elapsed time.Duration
	reach   reach
	// cover is the cover file read as sections, when the run recorded reach.
	cover coverLog
	// tail is the last maxTestOutputInError bytes of the output, for error
	// messages; set with captureTail and captureAll.
	tail string
	// text is the whole output; set with captureAll only.
	text string
}

// execute performs req. The returned error means the run could not be set up
// or started, not that the tests failed.
func execute(ctx context.Context, bin Binary, req request) (result, error) {
	inv := invocation{args: req.args, active: req.active, limit: req.limit, plain: req.plain, goRoot: req.goRoot, testLimits: req.testLimits, onLine: req.onLine}

	var coverPath string
	if req.cover {
		f, err := os.CreateTemp("", "gokaiju-cover-*")
		if err != nil {
			return result{}, fmt.Errorf("create cover file: %w", err)
		}
		coverPath = f.Name()
		defer os.Remove(coverPath)
		if err := f.Close(); err != nil {
			return result{}, fmt.Errorf("create cover file: %w", err)
		}
		inv.cover = coverPath
	}
	if req.capture != captureNone {
		f, err := os.CreateTemp("", "gokaiju-output-*")
		if err != nil {
			return result{}, fmt.Errorf("create output file: %w", err)
		}
		defer os.Remove(f.Name())
		defer f.Close()
		inv.output = f
	}

	var res result
	var err error
	res.outcome, res.elapsed, err = run(ctx, bin, inv)
	if err != nil {
		return result{}, fmt.Errorf("start %s: %w", bin.Path, err)
	}
	switch req.capture {
	case captureTail:
		res.tail = readTail(inv.output)
	case captureAll:
		data, err := os.ReadFile(inv.output.Name())
		if err != nil {
			return result{}, fmt.Errorf("read output: %w", err)
		}
		res.text = string(data)
		res.tail = string(data[max(0, len(data)-maxTestOutputInError):])
	}
	if req.cover {
		res.cover = readCover(coverPath)
		res.reach = res.cover.union()
	}
	return res, nil
}

// readTail returns the last maxTestOutputInError bytes written to f.
func readTail(f *os.File) string {
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	size := min(info.Size(), maxTestOutputInError)
	buf := make([]byte, size)
	n, err := f.ReadAt(buf, info.Size()-size)
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return string(buf[:n])
}

// readReach reads a cover file: everything reached in it, in any section (see
// parseCover).
func readReach(path string) reach { return readCover(path).union() }

// readCover reads a cover file as sections. A file that cannot be read is an
// empty log.
func readCover(path string) coverLog {
	data, err := os.ReadFile(path)
	if err != nil {
		return coverLog{init: newReach()}
	}
	return parseCover(data)
}
