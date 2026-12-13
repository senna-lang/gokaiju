//go:build darwin || linux

package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/gobuild"
	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/sandbox"
)

var (
	buildRoot string
	buildMu   sync.Mutex
	built     = map[string]builtModule{}
)

// builtModule is a fixture copied into a module of its own and built there.
type builtModule struct {
	dir    string // module directory
	binary string
	rel    string // package directory relative to dir
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gokaiju-runner-test-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	buildRoot = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// module copies testdata/<name> to <rel> inside a module of its own, builds the
// test binary there once per test process and returns where things are. The
// module is separate from this repository's, so that a sandbox copy holds
// the fixture only.
func module(t *testing.T, name, rel string) builtModule {
	t.Helper()
	buildMu.Lock()
	defer buildMu.Unlock()
	if m, ok := built[name]; ok {
		return m
	}
	dir, err := filepath.EvalSymlinks(buildRoot)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, name)
	pkgDir := filepath.Join(dir, rel)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/"+name+"\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join("testdata", name, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixture files for %s (%v)", name, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, filepath.Base(f)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := gobuild.TestBinary(context.Background(), pkgDir, nil, nil, filepath.Join(buildRoot, name+"-work"), filepath.Join(buildRoot, name+".test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Binary == "" {
		t.Fatalf("building %s: no binary (errors: %+v)", name, res.Errors)
	}
	m := builtModule{dir: dir, binary: res.Binary, rel: rel}
	built[name] = m
	return m
}

// binaryWith returns the fixture's binary with a sandbox pool of its own that
// lends at most limit copies, made below the returned directory.
func binaryWith(t *testing.T, name, rel string, limit int) (Binary, string) {
	t.Helper()
	m := module(t, name, rel)
	root := filepath.Join(t.TempDir(), "sandboxes")
	pool := sandbox.NewPool(m.dir, root, limit)
	t.Cleanup(func() { pool.Close() })
	return Binary{Path: m.binary, Pool: pool, Rel: m.rel}, root
}

// build returns the fixture's binary with a pool large enough for any test
// here.
func build(t *testing.T, name string) Binary {
	t.Helper()
	bin, _ := binaryWith(t, name, ".", 8)
	return bin
}

// uniqueSleep returns a sleep duration no other process on the machine uses,
// to find processes this test started.
func uniqueSleep() string {
	return fmt.Sprintf("%d.%06d", 40000+os.Getpid()%10000, time.Now().UnixNano()%1000000)
}

// waitNoSleepers fails the test if a `sleep <duration>` process is still
// alive after a short grace period for init to reap killed processes.
func waitNoSleepers(t *testing.T, duration string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		out, _ := exec.Command("pgrep", "-f", "sleep "+duration).Output()
		if strings.TrimSpace(string(out)) == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes left behind (pids %s)", strings.Fields(string(out)))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type routeWant struct {
	tests   []string
	covered bool
}

func TestMeasureRoutes(t *testing.T) {
	bin := build(t, "sample")
	wantMutants := map[int]routeWant{
		1: {[]string{"TestReached"}, true},
		2: {nil, false},                  // no test calls it
		3: {nil, true},                   // only the order-dependent test reaches it
		4: {[]string{"TestLoose"}, true}, // TestOrdered is not in the table
		5: {[]string{"TestLoose"}, true},
		6: {[]string{"TestLoop"}, true},
		7: {nil, false}, // no such site
	}
	wantProbes := map[int]routeWant{
		1: {[]string{"TestLoose"}, true}, // not the tests of mutant site 1
		2: {nil, true},
		3: {nil, false},
	}
	for _, workers := range []int{1, 4, 0} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			prof, err := Measure(context.Background(), bin, Options{Workers: workers})
			if err != nil {
				t.Fatal(err)
			}
			wantTests := []string{"TestReached", "TestA_Prepare", "TestLoose", "TestLoop"}
			if got := prof.Tests(); !reflect.DeepEqual(got, wantTests) {
				t.Errorf("Tests() = %v, want %v (TestOrdered fails alone)", got, wantTests)
			}
			for id, want := range wantMutants {
				tests, covered := prof.Route(id)
				if !reflect.DeepEqual(tests, want.tests) || covered != want.covered {
					t.Errorf("Route(%d) = %v, %v; want %v, %v", id, tests, covered, want.tests, want.covered)
				}
			}
			for id, want := range wantProbes {
				tests, covered := prof.RouteProbe(id)
				if !reflect.DeepEqual(tests, want.tests) || covered != want.covered {
					t.Errorf("RouteProbe(%d) = %v, %v; want %v, %v", id, tests, covered, want.tests, want.covered)
				}
			}
		})
	}
}

func TestBaselineFails(t *testing.T) {
	bin := build(t, "redbaseline")
	prof, err := Measure(context.Background(), bin, Options{})
	if !errors.Is(err, ErrBaselineFails) {
		t.Fatalf("err = %v, want ErrBaselineFails", err)
	}
	if prof != nil {
		t.Errorf("profile = %+v, want nil", prof)
	}
	if !strings.Contains(err.Error(), "Value() is not 2") {
		t.Errorf("error does not quote the failing test's output: %v", err)
	}
}

func TestVerdicts(t *testing.T) {
	bin := build(t, "sample")
	prof, err := Measure(context.Background(), bin, Options{})
	if err != nil {
		t.Fatal(err)
	}
	fast := Options{TimeoutMin: 500 * time.Millisecond, TimeoutCoefficient: 1}
	for _, tc := range []struct {
		name   string
		active int
		tests  []string
		want   mutant.Status
	}{
		{"checked mutant dies in its test", 1, []string{"TestReached"}, mutant.Killed},
		{"unchecked mutant survives everything", 5, []string{"TestLoose"}, mutant.Lived},
		// TestLoose alone survives; only the full run, where TestA_Prepare
		// has run before TestOrdered, detects it.
		{"narrowed survivor is killed by the full rerun", 4, []string{"TestLoose"}, mutant.Killed},
		{"no tests named: full run", 3, nil, mutant.Killed},
		{"no mutant active, full run", 0, nil, mutant.Lived},
		{"no mutant active, narrowed", 0, []string{"TestReached"}, mutant.Lived},
		{"endless loop times out", 6, []string{"TestLoop"}, mutant.TimedOut},
		{"endless loop times out in the full run", 6, nil, mutant.TimedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Test(context.Background(), bin, tc.active, Site{}, tc.tests, prof, fast)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("Test(active=%d, tests=%v) = %s, want %s", tc.active, tc.tests, got, tc.want)
			}
		})
	}
}

// Timing out must take the test's children and grandchildren with it, and a
// normal exit must not leave them either.
func TestTimeoutLeavesNoProcesses(t *testing.T) {
	bin := build(t, "sample")
	d := uniqueSleep()
	t.Setenv("SAMPLE_SLEEP", d)

	// Every run of TestLoop starts sleepers; Measure's runs exit normally.
	prof, err := Measure(context.Background(), bin, Options{})
	if err != nil {
		t.Fatal(err)
	}
	waitNoSleepers(t, d)

	start := time.Now()
	got, err := Test(context.Background(), bin, 6, Site{}, []string{"TestLoop"}, prof, Options{TimeoutMin: 500 * time.Millisecond, TimeoutCoefficient: 1})
	if err != nil || got != mutant.TimedOut {
		t.Fatalf("verdict = %s, err = %v, want TimedOut", got, err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %s, the limit was about 1s", elapsed)
	}
	waitNoSleepers(t, d)
}

func TestCancelStopsTheRunAndItsProcesses(t *testing.T) {
	bin := build(t, "sample")
	prof, err := Measure(context.Background(), bin, Options{})
	if err != nil {
		t.Fatal(err)
	}
	d := uniqueSleep()
	t.Setenv("SAMPLE_SLEEP", d)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(700*time.Millisecond, cancel)
	start := time.Now()
	got, err := Test(ctx, bin, 6, Site{}, []string{"TestLoop"}, prof, Options{TimeoutMin: time.Minute})
	if err != nil || got != mutant.TimedOut || ctx.Err() == nil {
		t.Fatalf("verdict = %s, err = %v, ctx.Err() = %v; want TimedOut after cancel", got, err, ctx.Err())
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %s after cancel at 0.7s", elapsed)
	}
	waitNoSleepers(t, d)

	if _, err := Measure(ctx, bin, Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Measure with a cancelled context: err = %v, want context.Canceled", err)
	}
}

// Every run uses a cover file of its own and removes it.
func TestNoTempFilesLeft(t *testing.T) {
	bin := build(t, "sample")
	redBin := build(t, "redbaseline")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	prof, err := Measure(context.Background(), bin, Options{Workers: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Test(context.Background(), bin, 4, Site{}, []string{"TestLoose"}, prof, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Measure(context.Background(), redBin, Options{}); !errors.Is(err, ErrBaselineFails) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("temporary files left behind: %v", entries)
	}
}

func TestReadReachIgnoresIncompleteAndForeignLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cover")
	content := "m1\np2\nm3\nm\nmx\np\nz9\nm0\nm-4\nm12"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	r := readReach(path)
	if want := (map[int]struct{}{1: {}, 3: {}}); !reflect.DeepEqual(r.mutants, want) {
		t.Errorf("mutants = %v, want %v", r.mutants, want)
	}
	if want := (map[int]struct{}{2: {}}); !reflect.DeepEqual(r.probes, want) {
		t.Errorf("probes = %v, want %v", r.probes, want)
	}
}

func TestParseListKeepsOnlyRunnableTests(t *testing.T) {
	out := "TestA\nExampleB\nFuzzC\nBenchmarkD\nok  \texample.com/p\t0.012s\n\n"
	want := []string{"TestA", "ExampleB", "FuzzC"}
	if got := parseList(out); !reflect.DeepEqual(got, want) {
		t.Errorf("parseList = %v, want %v", got, want)
	}
}

func TestRunArgsQuotesNames(t *testing.T) {
	got := runArgs([]string{"Test.A", "TestB"})
	want := []string{"-test.paniconexit0", "-test.v=test2json", "-test.timeout=10m0s", "-test.failfast=true", `-test.run=^(Test\.A|TestB)$`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("runArgs = %v, want %v", got, want)
	}
	wantAll := []string{"-test.paniconexit0", "-test.v=test2json", "-test.timeout=10m0s", "-test.failfast=true"}
	if got := runArgs(nil); !reflect.DeepEqual(got, wantAll) {
		t.Errorf("runArgs(nil) = %v, want %v (no -test.run)", got, wantAll)
	}
}

// Every argument is a flag word (-test.name or -test.name=value), as go test
// passes them: a value that stands alone would be a bare word in os.Args[1:].
func TestRunArgsAreAllFlags(t *testing.T) {
	for _, tests := range [][]string{nil, {"TestA"}, {"TestA", "TestB"}} {
		for _, a := range runArgs(tests) {
			if !strings.HasPrefix(a, "-test.") {
				t.Errorf("runArgs(%v) has the argument %q, want only -test.* flags", tests, a)
			}
		}
	}
}

// Runs that happen at the same time never share a directory: tests that write
// a file of a fixed name to their working directory pass however many run.
func TestConcurrentRunsDoNotShareADirectory(t *testing.T) {
	bin, _ := binaryWith(t, "cwd", "sub/cwd", 8)
	prof, err := Measure(context.Background(), bin, Options{Workers: 8})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"TestExclusiveA", "TestExclusiveB", "TestExclusiveC", "TestExclusiveD", "TestWhere", "TestHang", "TestFresh", "TestCrash", "TestEnv", "TestNoInstrumentation", "TestFail", "TestLeave", "TestSpawnLate"}
	if got := prof.Tests(); !reflect.DeepEqual(got, want) {
		t.Errorf("Tests() = %v, want all of %v (a test that failed alone was disturbed by another run)", got, want)
	}

	var wg sync.WaitGroup
	verdicts := make([]mutant.Status, 8)
	for i := range verdicts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var tests []string
			if i%2 == 0 {
				tests = []string{"TestExclusiveA", "TestExclusiveB"}
			}
			v, err := Test(context.Background(), bin, 0, Site{}, tests, prof, Options{})
			if err != nil {
				t.Error(err)
			}
			verdicts[i] = v
		}()
	}
	wg.Wait()
	for i, v := range verdicts {
		if v != mutant.Lived {
			t.Errorf("run %d: %s, want LIVED (no mutant is active; a Killed means a disturbed test)", i, v)
		}
	}
}

// Tests run in the package directory of a copy of the module, never in the
// original (TestWhere checks the directory from inside).
func TestRunsInACopyAtThePackageDirectory(t *testing.T) {
	m := module(t, "cwd", "sub/cwd")
	t.Setenv("CWD_ORIGINAL", m.dir)
	bin, root := binaryWith(t, "cwd", "sub/cwd", 1)
	if _, err := Measure(context.Background(), bin, Options{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	copies, err := os.ReadDir(root)
	if err != nil || len(copies) != 1 {
		t.Errorf("sandbox copies = %v (%v), want exactly one", copies, err)
	}
	if _, err := os.Stat(filepath.Join(m.dir, m.rel, "lock.txt")); err == nil {
		t.Error("a test wrote to the original package directory")
	}
}

// A run that was stopped leaves its copy in an unknown state, so the copy is
// thrown away: the next run starts from a clean one and does not see the
// debris. A run that ends by itself keeps its copy for reuse.
func TestStoppedRunDiscardsItsCopy(t *testing.T) {
	bin, root := binaryWith(t, "cwd", "sub/cwd", 1)
	prof, err := Measure(context.Background(), bin, Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	if copies, _ := os.ReadDir(root); len(copies) != 1 || copies[0].Name() != "copy-1" {
		t.Fatalf("after Measure: copies = %v, want copy-1 reused for every run", copies)
	}

	t.Setenv("CWD_HANG", "1")
	fast := Options{TimeoutMin: 200 * time.Millisecond, TimeoutCoefficient: 1}
	got, err := Test(context.Background(), bin, 0, Site{}, []string{"TestHang"}, prof, fast)
	if err != nil || got != mutant.TimedOut {
		t.Fatalf("TestHang: %s, %v; want TimedOut", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "copy-1")); !os.IsNotExist(err) {
		t.Errorf("the copy of the stopped run still exists (stat error: %v)", err)
	}

	// With limit 1, the same slot serves the next run, now from a new copy. The
	// whole-suite rerun of a survivor must not hang again.
	os.Unsetenv("CWD_HANG")
	got, err = Test(context.Background(), bin, 0, Site{}, []string{"TestFresh"}, prof, fast)
	if err != nil || got != mutant.Lived {
		t.Errorf("TestFresh after the stopped run: %s, %v; want Lived (a fresh copy has no debris)", got, err)
	}
	// The stopped runs (the run and the check of the set) each
	// threw their copy away; what is left is a copy made after the last of them.
	copies, err := os.ReadDir(root)
	if err != nil || len(copies) != 1 || copies[0].Name() == "copy-1" {
		t.Errorf("copies = %v (%v), want one replacement copy", copies, err)
	}
}

// A copy that cannot be made is an error of the tool, not a verdict.
func TestCopyFailureIsAnError(t *testing.T) {
	bin := build(t, "sample")
	prof, err := Measure(context.Background(), bin, Options{})
	if err != nil {
		t.Fatal(err)
	}
	broken := Binary{Path: bin.Path, Pool: sandbox.NewPool(filepath.Join(t.TempDir(), "missing"), t.TempDir(), 1), Rel: "."}
	if status, err := Test(context.Background(), broken, 0, Site{}, nil, prof, Options{}); err == nil {
		t.Errorf("Test = %s, nil; want an error (not Killed)", status)
	}
	if _, err := Measure(context.Background(), broken, Options{}); err == nil || errors.Is(err, ErrBaselineFails) {
		t.Errorf("Measure err = %v, want a copy error that is not a baseline failure", err)
	}
}

// A run that ends with a failure did not clean up after itself (a crash, an
// os.Exit, a panic skip the deferred calls), so its copy is thrown away like
// the copy of a stopped run; only a run that passed hands its copy on.
func TestFailedRunDiscardsItsCopy(t *testing.T) {
	bin, root := binaryWith(t, "cwd", "sub/cwd", 1)
	prof, err := Measure(context.Background(), bin, Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("CWD_CRASH", "1")
	got, err := Test(context.Background(), bin, 0, Site{}, []string{"TestCrash"}, prof, Options{})
	if err != nil || got != mutant.Killed {
		t.Fatalf("TestCrash: %s, %v; want Killed", got, err)
	}
	os.Unsetenv("CWD_CRASH")

	got, err = Test(context.Background(), bin, 0, Site{}, []string{"TestFresh"}, prof, Options{})
	if err != nil || got != mutant.Lived {
		t.Errorf("TestFresh after the crashed run: %s, %v; want Lived (the crashed run's copy must not be lent again)", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "copy-1")); !os.IsNotExist(err) {
		t.Errorf("the copy of the failed run still exists (stat error: %v)", err)
	}
}

// subsetLog reads the lines the subset fixture's tests append, each
// "<GOKAIJU_MUTANT> <arguments>", and empties the file.
func subsetLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// assertAttempts checks the run counts against the process log and that work
// time is recorded only for a kind that ran. Durations are not fixed.
func assertAttempts(t *testing.T, rec *AttemptRecorder, first, confirm, retry, check int64) {
	t.Helper()
	got := []AttemptStat{rec.First(), rec.Confirm(), rec.Retry(), rec.Check()}
	want := []int64{first, confirm, retry, check}
	names := []string{"first", "confirm", "retry", "check"}
	for i, st := range got {
		if st.Runs != want[i] {
			t.Errorf("%s runs = %d, want %d", names[i], st.Runs, want[i])
		}
		if (st.Runs == 0) != (st.Work == 0) {
			t.Errorf("%s runs = %d, work = %s; want work only when a run was counted", names[i], st.Runs, st.Work)
		}
	}
	if fb := rec.Fallback(); fb.Runs != 0 || fb.Work != 0 {
		t.Errorf("fallback = %+v, want zero", fb)
	}
}

// Fixed durations are summed per kind. Another kind's add does not land in
// the first bucket, and untouched kinds stay zero. This does not read the clock.
func TestAttemptRecorderSumsFixedDurationsPerKind(t *testing.T) {
	rec := &AttemptRecorder{}
	rec.add(kindFirst, 3*time.Millisecond)
	rec.add(kindFirst, 7*time.Millisecond)
	rec.add(kindCheck, 11*time.Millisecond)

	if got := rec.First(); got.Runs != 2 || got.Work != 10*time.Millisecond {
		t.Errorf("first = %+v, want 2 runs summing to 10ms", got)
	}
	if got := rec.Check(); got.Runs != 1 || got.Work != 11*time.Millisecond {
		t.Errorf("check = %+v, want 1 run of 11ms", got)
	}
	for _, got := range []AttemptStat{rec.Confirm(), rec.Retry(), rec.Fallback()} {
		if got.Runs != 0 || got.Work != 0 {
			t.Errorf("untouched kind = %+v, want zero", got)
		}
	}
}

// subsetSetup measures the subset fixture with its run log switched on.
func subsetSetup(t *testing.T) (Binary, *Profile, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "subset.log")
	t.Setenv("SUBSET_LOG", log)
	bin := build(t, "subset")
	prof, err := Measure(context.Background(), bin, Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	subsetLog(t, log)
	return bin, prof, log
}

const (
	allArgs      = "-test.paniconexit0 -test.v=test2json -test.timeout=10m0s -test.failfast=true"
	narrowedArgs = allArgs + " -test.run=^(TestA|TestB)$"
)

// A narrowed set can fail without any mutant: in the normal order TestC runs
// between TestA and TestB, and without it TestB sees the state TestA left.
// Both reach site 1, so the set is {TestA, TestB}. Its failure says nothing
// about the mutant: the set is checked without a mutant, found unusable, and
// the mutant is judged by the whole suite, which it survives.
func TestNarrowedSetThatFailsWithoutAMutantIsNotTrusted(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, covered := prof.Route(1)
	if !covered || !reflect.DeepEqual(tests, []string{"TestA", "TestB"}) {
		t.Fatalf("Route(1) = %v, %v; want [TestA TestB]", tests, covered)
	}

	rec := &AttemptRecorder{}
	// fastest false: this log is the unprobed decision, including under -tags=fastestprobe.
	got, err := decide(context.Background(), bin, 1, Site{}, tests, prof, Options{Attempts: rec}, false)
	if err != nil || got != mutant.Lived {
		t.Fatalf("verdict = %s, %v; want Lived (the narrowed failure was not the mutant's)", got, err)
	}
	want := []string{"1 " + narrowedArgs, "0 " + narrowedArgs, "1 " + allArgs}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 1, 0, 1, 1)
}

// A narrowed set that passes without a mutant is trusted when it fails with
// one, and the check is made once per set, not once per mutant. Site 3 is
// reached by TestA and TestC, a set that passes without a mutant.
func TestNarrowedSetThatPassesWithoutAMutantIsTrustedAndCheckedOnce(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	if !reflect.DeepEqual(tests, []string{"TestA", "TestC"}) {
		t.Fatalf("Route(3) = %v, want [TestA TestC]", tests)
	}
	run := "-test.run=^(TestA|TestC)$"
	rec := &AttemptRecorder{}
	opts := Options{Attempts: rec}
	for range 2 {
		// fastest false: this log is the unprobed decision, including under -tags=fastestprobe.
		got, err := decide(context.Background(), bin, 3, Site{}, tests, prof, opts, false)
		if err != nil || got != mutant.Killed {
			t.Fatalf("verdict = %s, %v; want Killed", got, err)
		}
	}
	want := []string{
		"3 " + allArgs + " " + run, "0 " + allArgs + " " + run, // mutant, then the check of the set
		"3 " + allArgs + " " + run, // the second mutant: the set is known
	}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 2, 0, 0, 1)
}

// A set of one test needs no check: Measure ran it alone without a mutant and
// it passed (a test that fails alone is not in the table), which is the same
// run. A failure is the mutant's, and the run that shows it is the only one.
func TestSingleTestSetIsNotCheckedWithoutAMutant(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(2)
	if !reflect.DeepEqual(tests, []string{"TestA"}) {
		t.Fatalf("Route(2) = %v, want [TestA]", tests)
	}
	rec := &AttemptRecorder{}
	got, err := Test(context.Background(), bin, 2, Site{}, tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed", got, err)
	}
	if got, want := subsetLog(t, log), []string{"2 " + allArgs + " -test.run=^(TestA)$"}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q, want only the mutant's run %q", got, want)
	}
	assertAttempts(t, rec, 1, 0, 0, 0)
}

// Sets are checked once even when many mutants ask at the same time.
func TestSetCheckIsSharedByConcurrentMutants(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	rec := &AttemptRecorder{}
	opts := Options{Attempts: rec}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// fastest false: the shared check is counted on the unprobed path, including under -tags=fastestprobe.
			if got, err := decide(context.Background(), bin, 3, Site{}, tests, prof, opts, false); err != nil || got != mutant.Killed {
				t.Errorf("verdict = %s, %v; want Killed", got, err)
			}
		}()
	}
	wg.Wait()
	checks := 0
	for _, l := range subsetLog(t, log) {
		if strings.HasPrefix(l, "0 ") {
			checks++
		}
	}
	if checks != 1 {
		t.Errorf("the set was checked %d times, want once", checks)
	}
	assertAttempts(t, rec, 6, 0, 0, 1)
}

// When the tests that reach a mutant are all the tests, narrowing is pointless:
// the suite runs once, not twice.
func TestWholeSuiteIsNotRunNarrowedFirst(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, covered := prof.Route(4)
	if !covered || len(tests) != len(prof.Tests()) {
		t.Fatalf("Route(4) = %v, %v; want every test", tests, covered)
	}
	rec := &AttemptRecorder{}
	got, err := Test(context.Background(), bin, 4, Site{}, tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Lived {
		t.Fatalf("verdict = %s, %v; want Lived", got, err)
	}
	if got, want := subsetLog(t, log), []string{"4 " + allArgs}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	assertAttempts(t, rec, 1, 0, 0, 0)
}

// A test that fails the ordinary way leaves its directory as it was, so the
// copy is lent again: failing mutants do not cost a copy each. The run is made
// directly: through Test, the check of the narrowed set and the whole-suite
// run would also run tests that create and remove files, which changes the
// directory's modification time, and the comparison is meant to notice that.
func TestPlainFailureKeepsTheCopy(t *testing.T) {
	bin, root := binaryWith(t, "cwd", "sub/cwd", 1)
	if _, err := Measure(context.Background(), bin, Options{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	before := bin.Pool.Stats()

	t.Setenv("CWD_FAIL", "1")
	for range 3 {
		out, _, err := run(context.Background(), bin, invocation{args: runArgs([]string{"TestFail"}), limit: time.Minute})
		if err != nil || out != exitedNonZero {
			t.Fatalf("run: %v, %v; want a failure", out, err)
		}
	}
	after := bin.Pool.Stats()
	if after.Copies != before.Copies || after.Discards != before.Discards {
		t.Errorf("copies %d -> %d, discards %d -> %d; want the one copy kept", before.Copies, after.Copies, before.Discards, after.Discards)
	}
	if after.Compares != before.Compares+3 {
		t.Errorf("comparisons %d -> %d, want 3 more", before.Compares, after.Compares)
	}
	if copies, _ := os.ReadDir(root); len(copies) != 1 {
		t.Errorf("copies on disk = %v, want one", copies)
	}
}

// Making a file and removing it again changes nothing that is left: the copy
// is as it was (a directory's modification time is not compared), so a
// failing run that did only that keeps its copy.
func TestFailureThatOnlyMadeAndRemovedAFileKeepsTheCopy(t *testing.T) {
	bin, _ := binaryWith(t, "cwd", "sub/cwd", 1)
	if _, err := Measure(context.Background(), bin, Options{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	before := bin.Pool.Stats()

	t.Setenv("CWD_FAIL", "1")
	// TestExclusiveA makes and removes lock.txt, then TestFail fails.
	out, _, err := run(context.Background(), bin, invocation{args: runArgs([]string{"TestExclusiveA", "TestFail"}), limit: time.Minute})
	if err != nil || out != exitedNonZero {
		t.Fatalf("run: %v, %v; want a failure", out, err)
	}
	if after := bin.Pool.Stats(); after.Discards != before.Discards {
		t.Errorf("discards %d -> %d, want the copy kept: nothing was left in it", before.Discards, after.Discards)
	}
}

// A run that passed is held to the same standard: a file it leaves behind
// makes its copy different from the one every other run starts from, so the
// copy is thrown away. Before the files are left, the same run keeps its copy.
func TestPassingRunThatLeftAFileDiscardsItsCopy(t *testing.T) {
	bin, root := binaryWith(t, "cwd", "sub/cwd", 1)
	if _, err := Measure(context.Background(), bin, Options{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	passing := func() {
		t.Helper()
		out, _, err := run(context.Background(), bin, invocation{args: runArgs([]string{"TestLeave"}), limit: time.Minute})
		if err != nil || out != exitedZero {
			t.Fatalf("run: %v, %v; want a pass", out, err)
		}
	}

	before := bin.Pool.Stats()
	passing()
	if after := bin.Pool.Stats(); after.Discards != before.Discards {
		t.Errorf("a clean passing run discarded its copy")
	}

	t.Setenv("CWD_LEAVE", "1")
	before = bin.Pool.Stats()
	passing()
	after := bin.Pool.Stats()
	if after.Discards != before.Discards+1 {
		t.Errorf("discards %d -> %d, want the copy with left.txt thrown away", before.Discards, after.Discards)
	}
	os.Unsetenv("CWD_LEAVE")
	passing() // runs in the replacement, which has no left.txt
	if _, err := os.Stat(filepath.Join(root, "copy-1")); !os.IsNotExist(err) {
		t.Errorf("the dirty copy still exists (stat error: %v)", err)
	}
}

// A profile that was not measured cannot check a set of tests; that must not
// pass silently as "the set holds", whatever the size of the set.
func TestUnmeasuredProfileCannotCheckASet(t *testing.T) {
	bin, _ := binaryWith(t, "cwd", "sub/cwd", 1)
	t.Setenv("CWD_FAIL", "1")
	for _, tests := range [][]string{{"TestFail"}, {"TestFail", "TestFresh"}} {
		if status, err := Test(context.Background(), bin, 0, Site{}, tests, nil, Options{}); err == nil {
			t.Errorf("Test(%v) = %s with nothing to check the failed set against, want an error", tests, status)
		}
	}
}

// A process a test left behind is killed and waited for before the copy is
// looked at, so it cannot write into a copy that was already judged clean:
// the copy is lent again, and the late file never appears.
func TestLeftBehindProcessIsGoneBeforeTheCopyIsJudged(t *testing.T) {
	bin, root := binaryWith(t, "cwd", "sub/cwd", 1)
	if _, err := Measure(context.Background(), bin, Options{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	before := bin.Pool.Stats()

	t.Setenv("CWD_SPAWN", "1")
	out, _, err := run(context.Background(), bin, invocation{args: runArgs([]string{"TestSpawnLate"}), limit: time.Minute})
	if err != nil || out != exitedZero {
		t.Fatalf("run: %v, %v; want a pass", out, err)
	}
	time.Sleep(800 * time.Millisecond) // longer than the child's delay
	if after := bin.Pool.Stats(); after.Discards != before.Discards {
		t.Errorf("the copy was discarded: the child was killed with the run and wrote nothing")
	}
	if _, err := os.Stat(filepath.Join(root, "copy-1", "sub", "cwd", "late.txt")); err == nil {
		t.Error("late.txt appeared: the left-behind process was not killed")
	}
}

// The child gets the environment go test gives: PWD is its working directory
// (TestEnv checks it) and the toolchain's bin directory is first in PATH.
func TestEnvironmentIsTheOneGoTestGives(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGo := filepath.Join(root, "bin", "go")
	if err := os.WriteFile(fakeGo, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CWD_EXPECT_GO", fakeGo)
	bin, _ := binaryWith(t, "cwd", "sub/cwd", 4)

	if _, err := Measure(context.Background(), bin, Options{Workers: 2, GoRoot: root}); err != nil {
		t.Errorf("with GoRoot: %v", err)
	}
	if _, err := Measure(context.Background(), bin, Options{Workers: 2}); !errors.Is(err, ErrBaselineFails) {
		t.Errorf("without GoRoot the go on PATH is the caller's, not %s; err = %v, want ErrBaselineFails", fakeGo, err)
	}
}

// Without a PATH to start from and without a GOROOT there is no PATH to set:
// an empty PATH= would make the child look for programs in the current
// directory only.
func TestEnvironDoesNotInventAPath(t *testing.T) {
	t.Setenv("PATH", "")
	os.Unsetenv("PATH")
	for _, kv := range (invocation{}).environ("/work") {
		if strings.HasPrefix(kv, "PATH=") {
			t.Errorf("environment has %q, want no PATH", kv)
		}
	}
	env := (invocation{goRoot: "/go"}).environ("/work")
	if !slices.Contains(env, "PATH=/go/bin") || !slices.Contains(env, "PWD=/work") {
		t.Errorf("environment = %v, want PATH=/go/bin and PWD=/work", env)
	}
}

func TestPrependPath(t *testing.T) {
	for _, tc := range []struct{ goRoot, path, want string }{
		{"", "/usr/bin", "/usr/bin"},
		{"/go", "/usr/bin:/bin", "/go/bin:/usr/bin:/bin"},
		{"/go", "", "/go/bin"},
		{"/go", "/go/bin:/usr/bin", "/go/bin:/usr/bin"},
		{"/go", "/go/bin", "/go/bin"},
		{"/go", "/usr/bin:/go/bin", "/go/bin:/usr/bin:/go/bin"},
	} {
		if got := prependPath(tc.goRoot, tc.path); got != tc.want {
			t.Errorf("prependPath(%q, %q) = %q, want %q", tc.goRoot, tc.path, got, tc.want)
		}
	}
}

// Baseline runs a binary without any gokaiju variable; Measure runs the
// instrumented one with them. A test that tells them apart fails in the
// second and passes in the first, and the error says what failed.
func TestBaselineWithoutInstrumentation(t *testing.T) {
	t.Setenv("CWD_NO_INSTRUMENTATION", "1")
	bin, _ := binaryWith(t, "cwd", "sub/cwd", 2)

	_, err := Measure(context.Background(), bin, Options{Workers: 1})
	var be *BaselineError
	if !errors.As(err, &be) || !errors.Is(err, ErrBaselineFails) {
		t.Fatalf("Measure err = %v, want a *BaselineError wrapping ErrBaselineFails", err)
	}
	if be.What != "running the suite" || !strings.Contains(be.Output, "GOKAIJU_MUTANT") {
		t.Errorf("BaselineError = %+v, want the suite's output naming GOKAIJU_MUTANT", be)
	}

	if err := Baseline(context.Background(), bin, Options{}); err != nil {
		t.Errorf("Baseline = %v, want nil: the plain run has no gokaiju variable", err)
	}
}

// manyTests builds a module with a first test, `fillers` empty tests with long
// names and a last test; the first calls Early (site 1), the last calls Late
// (site 2). The list of their names is much longer than the output a failing
// run keeps for its error message.
func manyTests(t *testing.T, fillers int) (Binary, []string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "mod")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hook, err := os.ReadFile(filepath.Join("testdata", "subset", "hook.go"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var tests strings.Builder
	tests.WriteString("package manylist\n\nimport \"testing\"\n\n")
	add := func(name, body string) {
		names = append(names, name)
		fmt.Fprintf(&tests, "func %s(t *testing.T) { %s }\n", name, body)
	}
	add("TestFirstOne", "Early(1, 1)")
	for i := range fillers {
		add(fmt.Sprintf("TestFillerWithAVeryLongNameThatTakesUpSpaceInTheTestListing_Number%04d", i), "")
	}
	add("TestLastOne", "Late(1, 1)")
	files := map[string]string{
		"go.mod":           "module example.com/manylist\n\ngo 1.25\n",
		"hook.go":          strings.Replace(string(hook), "package subset", "package manylist", 1),
		"manylist.go":      "package manylist\n\nfunc Early(a, b int) int { return hookAdd(a, b, 1) }\n\nfunc Late(a, b int) int { return hookAdd(a, b, 2) }\n",
		"manylist_test.go": tests.String(),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	res, err := gobuild.TestBinary(context.Background(), real, nil, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "manylist.test"))
	if err != nil || res.Binary == "" {
		t.Fatalf("build: %v %+v", err, res)
	}
	pool := sandbox.NewPool(real, filepath.Join(tmp, "sandboxes"), 8)
	t.Cleanup(func() { pool.Close() })
	return Binary{Path: res.Binary, Pool: pool, Rel: "."}, names
}

// The list of test names is read whole. Kept to the last few kilobytes (what
// is quoted in an error message), the first tests would be missing from the
// table: never run alone, never named as reaching a mutation site.
func TestMeasureReadsTheWholeTestList(t *testing.T) {
	bin, names := manyTests(t, 300)
	if total := len(strings.Join(names, "\n")); total < 5*maxTestOutputInError {
		t.Fatalf("the list is %d bytes, the test needs it much longer than %d", total, maxTestOutputInError)
	}
	prof, err := Measure(context.Background(), bin, Options{Workers: 4})
	if err != nil {
		t.Fatal(err)
	}
	if got := prof.Tests(); !reflect.DeepEqual(got, names) {
		t.Errorf("Tests() has %d of the %d tests; first %q, last %q", len(got), len(names), first(got), last(got))
	}
	if prof.listed != len(names) {
		t.Errorf("listed = %d, want %d", prof.listed, len(names))
	}
	if got, covered := prof.Route(1); !covered || !reflect.DeepEqual(got, []string{"TestFirstOne"}) {
		t.Errorf("Route(1) = %v, %v; want [TestFirstOne], the first test of the list", got, covered)
	}
	if got, covered := prof.Route(2); !covered || !reflect.DeepEqual(got, []string{"TestLastOne"}) {
		t.Errorf("Route(2) = %v, %v; want [TestLastOne]", got, covered)
	}
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func last(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[len(s)-1]
}

// verdictWith runs mutant id of the subset fixture with the given tests (nil:
// the whole suite) and options, and returns the verdict and how long it took.
func verdictWith(t *testing.T, bin Binary, prof *Profile, id int, tests []string, opts Options) (mutant.Status, time.Duration) {
	t.Helper()
	start := time.Now()
	got, err := Test(context.Background(), bin, id, Site{}, tests, prof, opts)
	if err != nil {
		t.Fatal(err)
	}
	return got, time.Since(start)
}

// Site 5 makes TestSlow (about 300 ms by itself) 1.5 s slower and changes no
// result. With the default limit (2 s + 10 times the measured time) the run is
// not too slow.
func TestSlowMutantIsNotTimedOutUnderTheDefaultLimit(t *testing.T) {
	bin, prof, _ := subsetSetup(t)
	tests, _ := prof.Route(5)
	if got, _ := verdictWith(t, bin, prof, 5, tests, Options{}); got != mutant.Lived {
		t.Errorf("verdict = %s, want Lived: the mutant is slow but within the limit", got)
	}
}

// The limit of a run is TimeoutMin + TimeoutCoefficient * the measured time of
// the tests it runs. TestSlow measures about 300 ms; the run with the mutant
// takes about 1.8 s. With a minimum of 100 ms the limit is 2.5 s for a
// coefficient of 8 (enough) and 0.4 s for 1 (not enough). A limit that left
// out the measured time, or the coefficient, would time out the first.
func TestLimitIsTheMinimumPlusTheCoefficientTimesTheMeasuredTime(t *testing.T) {
	bin, prof, _ := subsetSetup(t)
	tests, _ := prof.Route(5)
	for _, tc := range []struct {
		coefficient float64
		want        mutant.Status
	}{{8, mutant.Lived}, {1, mutant.TimedOut}} {
		got, _ := verdictWith(t, bin, prof, 5, tests, Options{TimeoutMin: 100 * time.Millisecond, TimeoutCoefficient: tc.coefficient})
		if got != tc.want {
			t.Errorf("coefficient %v: verdict = %s, want %s", tc.coefficient, got, tc.want)
		}
	}
}

// The limit of a narrowed run is made of the measured time of the tests it
// runs, not of the whole suite. Here the whole suite is long (TestBulk takes
// 2 s) and TestSlow short: the run with the mutant (1.8 s) is over the limit
// of the narrowed run (100 ms + 2 * 300 ms) and within the limit the whole
// suite's time would give (100 ms + 2 * 2.4 s), and it is stopped at the
// narrowed limit.
func TestNarrowedLimitComesFromTheNarrowedTestsTime(t *testing.T) {
	t.Setenv("SUBSET_BULK", "1")
	bin, prof, _ := subsetSetup(t)
	tests, _ := prof.Route(5)
	got, elapsed := verdictWith(t, bin, prof, 5, tests, Options{TimeoutMin: 100 * time.Millisecond, TimeoutCoefficient: 2})
	if got != mutant.TimedOut {
		t.Errorf("verdict = %s, want TimedOut at the narrowed run's limit", got)
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("took %s, want about 0.7 s: the narrowed limit, not the whole suite's", elapsed)
	}
}

// The limit of a run of the whole suite is made of the measured time of the
// whole suite.
func TestWholeSuiteLimitComesFromItsMeasuredTime(t *testing.T) {
	bin, prof, _ := subsetSetup(t)
	for _, tc := range []struct {
		coefficient float64
		want        mutant.Status
	}{{8, mutant.Lived}, {1, mutant.TimedOut}} {
		got, _ := verdictWith(t, bin, prof, 5, nil, Options{TimeoutMin: 100 * time.Millisecond, TimeoutCoefficient: tc.coefficient})
		if got != tc.want {
			t.Errorf("coefficient %v: verdict = %s, want %s", tc.coefficient, got, tc.want)
		}
	}
}

// A mutant that never ends is TimedOut, narrowed or in the whole suite, and
// stopped at the limit.
func TestEndlessMutantIsTimedOutNarrowedAndWhole(t *testing.T) {
	bin, prof, _ := subsetSetup(t)
	tests, _ := prof.Route(6)
	opts := Options{TimeoutMin: 300 * time.Millisecond, TimeoutCoefficient: 1}
	for name, set := range map[string][]string{"narrowed": tests, "whole suite": nil} {
		got, elapsed := verdictWith(t, bin, prof, 6, set, opts)
		if got != mutant.TimedOut {
			t.Errorf("%s: verdict = %s, want TimedOut", name, got)
		}
		if elapsed > 5*time.Second {
			t.Errorf("%s: took %s, the limit was about 1 s", name, elapsed)
		}
	}
}

// earlySetup measures the early fixture.
func earlySetup(t *testing.T) (Binary, *Profile) {
	t.Helper()
	bin := build(t, "early")
	prof, err := Measure(context.Background(), bin, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	return bin, prof
}

// Site 1 never returns in TestShort, a test that takes a few milliseconds
// alone, and the tests before it take about 0.8 s. The run of the whole suite
// is allowed 0.5 s + 10 times its measured time (more than 10 s); TestShort
// alone 0.5 s + 10 times its own (about 0.55 s). The run is stopped at the
// second limit: less than half of the first.
func TestEndlessTestIsStoppedAtItsOwnLimit(t *testing.T) {
	bin, prof := earlySetup(t)
	opts := Options{TimeoutMin: 500 * time.Millisecond, TimeoutCoefficient: 10}
	wholeLimit := opts.limit(prof.fullTime)
	got, elapsed := verdictWith(t, bin, prof, 1, nil, opts)
	if got != mutant.TimedOut {
		t.Fatalf("verdict = %s, want TimedOut", got)
	}
	if elapsed >= wholeLimit/2 {
		t.Errorf("took %s, want less than half of the whole run's limit %s", elapsed, wholeLimit)
	}
}

// A mutant that is slow but finishes is not stopped: TestShort takes 250 ms
// longer, many times its time alone and within its limit.
func TestSlowTestWithinItsLimitIsNotStopped(t *testing.T) {
	bin, prof := earlySetup(t)
	got, _ := verdictWith(t, bin, prof, 2, nil, Options{TimeoutMin: 500 * time.Millisecond, TimeoutCoefficient: 10})
	if got != mutant.Lived {
		t.Errorf("verdict = %s, want Lived", got)
	}
}

// Parallel tests run at once, after the sequential ones. Site 3 makes TestParA
// 1.2 s slower: over its own limit (0.3 s + 3 times 0.1 s) and within the
// limit of the whole run. No per-test limit is used once tests resume in
// parallel, so the run is not stopped.
func TestParallelTestsAreNotStoppedByAPerTestLimit(t *testing.T) {
	bin, prof := earlySetup(t)
	got, _ := verdictWith(t, bin, prof, 3, nil, Options{TimeoutMin: 300 * time.Millisecond, TimeoutCoefficient: 3})
	if got != mutant.Lived {
		t.Errorf("verdict = %s, want Lived", got)
	}
}

// Lines a test writes itself that look like events are not events: TestNoisy
// claims that TestShort started (limit 0.2 s + 3 times a few milliseconds) and
// then takes 0.6 s; it must not be stopped for it.
func TestOutputThatLooksLikeEventsIsNotMistakenForThem(t *testing.T) {
	t.Setenv("EARLY_NOISY", "1")
	bin, prof := earlySetup(t)
	got, _ := verdictWith(t, bin, prof, 0, nil, Options{TimeoutMin: 200 * time.Millisecond, TimeoutCoefficient: 3})
	if got != mutant.Lived {
		t.Errorf("verdict = %s, want Lived (no mutant active, nothing to stop)", got)
	}
}

// markedSetup measures the marked fixture; its binary marks its tests. The
// log of the runs is switched on after the measuring and returned with the
// number of the tests of the suite.
func markedSetup(t *testing.T, marks bool) (Binary, *Profile, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "marked.log")
	t.Setenv("MARKED_LOG", log)
	bin := build(t, "marked")
	bin.MarksTests = marks
	prof, err := Measure(context.Background(), bin, Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	logLines(t, log)
	return bin, prof, log
}

// logLines reads the lines the marked fixture's tests append and empties the
// file.
func logLines(t *testing.T, path string) []string {
	t.Helper()
	return subsetLog(t, path)
}

const markedAll = "-test.paniconexit0 -test.v=test2json -test.timeout=10m0s -test.failfast=true"

func markedRun(tests ...string) string {
	return markedAll + " -test.run=^(" + strings.Join(tests, "|") + ")$"
}

// Measure reads the cover file of the run of the whole suite as sections and
// gets the reach of each test as it ran there.
func TestMeasureKnowsWhatEachTestReachedInTheWholeRun(t *testing.T) {
	_, prof, _ := markedSetup(t, true)
	if prof.tr == nil {
		t.Fatal("no per-test reach although the binary marks its tests")
	}
	want := map[string][]int{
		"TestHeavy": nil,
		"TestPrep":  {1},
		"TestState": {6}, // only in the state TestPrep left
		"TestOther": {3, 6},
		"TestNeeds": {1}, // site 1 again: reached before, recorded once per section
	}
	for test, ids := range want {
		r := prof.tr.byTest[test]
		got := []int{}
		for _, id := range []int{1, 2, 3, 4, 5, 6} {
			if r.has(MutantSite(id)) {
				got = append(got, id)
			}
		}
		if len(ids) == 0 {
			ids = []int{}
		}
		if !reflect.DeepEqual(got, ids) {
			t.Errorf("%s reached %v, want %v", test, got, ids)
		}
	}
	if !prof.tr.init.has(MutantSite(7)) {
		t.Error("site 7 is reached by the package's initialisation, before any test: want it in init")
	}
}

// A binary that does not say it marks its tests has no per-test reach.
func TestMeasureWithoutMarksHasNoPerTestReach(t *testing.T) {
	_, prof, _ := markedSetup(t, false)
	if prof.tr != nil {
		t.Error("per-test reach for a binary that does not mark its tests")
	}
}

// A survivor of the narrowed run is confirmed by the tests that can matter to
// it, not by the whole suite: TestHeavy, which reaches no site, does not run.
// Site 1 is reached alone by TestPrep (unchecked) and, in the whole run, by
// TestNeeds, which checks it and does not pass alone: the confirmation is
// {TestPrep, TestNeeds} and kills the mutant.
func TestSurvivorIsConfirmedByTheTestsThatReachItsSite(t *testing.T) {
	bin, prof, log := markedSetup(t, true)
	tests, _ := prof.Route(1)
	if !reflect.DeepEqual(tests, []string{"TestPrep"}) {
		t.Fatalf("Route(1) = %v, want [TestPrep]", tests)
	}
	rec := &AttemptRecorder{}
	got, err := Test(context.Background(), bin, 1, MutantSite(1), tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed by TestNeeds", got, err)
	}
	want := []string{
		"1 " + markedRun("TestPrep"),
		"1 " + markedRun("TestPrep", "TestNeeds"),
		"0 " + markedRun("TestPrep", "TestNeeds"), // the set passes without the mutant
	}
	if got := logLines(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 1, 1, 0, 1)
}

// A confirmation set that is the set already run is not run twice. In the
// flat variant every test passes alone; site 3 is reached by TestOther only.
func TestSurvivorWhoseConfirmationIsTheSetAlreadyRunIsNotRunAgain(t *testing.T) {
	t.Setenv("MARKED_FLAT", "1")
	bin, prof, log := markedSetup(t, true)
	tests, _ := prof.Route(3)
	if !reflect.DeepEqual(tests, []string{"TestOther"}) {
		t.Fatalf("Route(3) = %v, want [TestOther]", tests)
	}
	rec := &AttemptRecorder{}
	got, err := Test(context.Background(), bin, 3, MutantSite(3), tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Lived {
		t.Fatalf("verdict = %s, %v; want Lived", got, err)
	}
	if got, want := logLines(t, log), []string{"3 " + markedRun("TestOther")}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q, want only %q", got, want)
	}
	assertAttempts(t, rec, 1, 0, 0, 0)
}

// Without per-test reach the survivor is confirmed by the whole suite, as
// before.
func TestSurvivorIsConfirmedByTheWholeSuiteWithoutPerTestReach(t *testing.T) {
	t.Setenv("MARKED_FLAT", "1")
	bin, prof, log := markedSetup(t, false)
	tests, _ := prof.Route(3)
	rec := &AttemptRecorder{}
	got, err := Test(context.Background(), bin, 3, MutantSite(3), tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Lived {
		t.Fatalf("verdict = %s, %v; want Lived", got, err)
	}
	want := []string{"3 " + markedRun("TestOther"), "3 " + markedAll}
	if got := logLines(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 1, 1, 0, 0)
}

// A confirmation set that fails without a mutant is not used: the tests that
// fail alone are part of every confirmation (nothing is known about what they
// reach), and TestNeeds without TestPrep fails. The whole suite decides.
func TestConfirmationThatFailsWithoutAMutantFallsBackToTheWholeSuite(t *testing.T) {
	bin, prof, log := markedSetup(t, true)
	tests, _ := prof.Route(3)
	rec := &AttemptRecorder{}
	got, err := Test(context.Background(), bin, 3, MutantSite(3), tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Lived {
		t.Fatalf("verdict = %s, %v; want Lived", got, err)
	}
	want := []string{
		"3 " + markedRun("TestOther"),              // the narrowed set survives
		"3 " + markedRun("TestOther", "TestNeeds"), // the confirmation fails: TestNeeds alone
		"0 " + markedRun("TestOther", "TestNeeds"), // it fails without the mutant too
		"3 " + markedAll,                           // the whole suite decides
	}
	if got := logLines(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 1, 1, 1, 1)
}

// Baseline reports a suite that fails without any instrumentation variable.
func TestBaselineReportsAFailingSuite(t *testing.T) {
	bin := build(t, "redbaseline")
	if err := Baseline(context.Background(), bin, Options{}); !errors.Is(err, ErrBaselineFails) {
		t.Errorf("Baseline = %v, want ErrBaselineFails", err)
	}
}

// A run stopped by its time limit is timedOut; one stopped because the caller
// cancelled is canceled. The two are told apart by the context.
func TestStoppedRunsAreToldApart(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()

	out, _, _, err := runIn(context.Background(), sleep, dir, invocation{args: []string{"30"}, limit: 200 * time.Millisecond, plain: true})
	if err != nil || out != timedOut {
		t.Errorf("run past its limit: outcome %v, err %v; want timedOut", out, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	out, _, _, err = runIn(ctx, sleep, dir, invocation{args: []string{"30"}, limit: time.Minute, plain: true})
	if err != nil || out != canceled {
		t.Errorf("cancelled run: outcome %v, err %v; want canceled", out, err)
	}
}
