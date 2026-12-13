// End-to-end tests of the gokaiju command: they build the real binary, run it
// on the fixture modules in testdata/ and check the completion conditions C1
// to C9 of the specification, usage errors and interruption, and the behaviour
// that came with real projects: parallel runs that must not share a directory
// (TestSharedDirectory, TestWorkersAgree), files that runs leave behind
// (TestCrashedRunLeavesNoDebris, TestLeftoverFromPassingRuns), the name and
// the arguments of the test binary (TestBinaryName, TestBinaryArguments), a
// failure only the instrumented binary has (TestFailureOnlyInInstrumentedBinary),
// a package that does not build (TestPackageThatDoesNotBuild) and a list of
// hundreds of tests (TestManyTests).
//
// Each fixture documents, next to the code, why every mutant is detected or
// not; want.json holds those verdicts (position, operator, status), so a
// mismatch means gokaiju changed behaviour, not that a value moved.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/report"
)

var gokaijuBin string

// TestMain builds the command once, outside the repository, and runs every
// test from the repository root, where testdata/ lives.
func TestMain(m *testing.M) {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	root := wd
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			fmt.Fprintf(os.Stderr, "gokaiju e2e: go.mod not found above %s\n", wd)
			os.Exit(1)
		}
		root = parent
	}
	dir, err := os.MkdirTemp("", "gokaiju-e2e-*")
	if err != nil {
		panic(err)
	}
	gokaijuBin = filepath.Join(dir, "gokaiju")
	cmd := exec.Command("go", "build", "-o", gokaijuBin, ".")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	if err := os.Chdir(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type outcome struct {
	stdout, stderr string
	code           int
}

// start prepares a gokaiju invocation from the repository root.
func start(ctx context.Context, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	return startEnv(ctx, nil, args...)
}

// startEnv is start with more variables in the environment ("NAME=value").
func startEnv(ctx context.Context, env []string, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	cmd := exec.CommandContext(ctx, gokaijuBin, args...)
	cmd.Env = append(cleanEnv(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	return cmd, &stdout, &stderr
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("gokaiju did not run: %v", err)
	}
	return exitErr.ExitCode()
}

// gokaiju runs the command to completion within limit.
func gokaiju(t *testing.T, limit time.Duration, args ...string) outcome {
	t.Helper()
	return gokaijuEnv(t, limit, nil, args...)
}

// gokaijuEnv is gokaiju with more variables in the environment.
func gokaijuEnv(t *testing.T, limit time.Duration, env []string, args ...string) outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd, stdout, stderr := startEnv(ctx, env, args...)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("gokaiju %v did not finish within %s\nstdout:\n%s\nstderr:\n%s", args, limit, stdout, stderr)
	}
	return outcome{stdout.String(), stderr.String(), exitCode(t, err)}
}

// mutate runs gokaiju on testdata/<name> and returns its output and report.
func mutate(t *testing.T, name string, extra ...string) (outcome, report.Result) {
	t.Helper()
	return mutateEnv(t, name, nil, extra...)
}

// mutateEnv is mutate with more variables in the environment.
func mutateEnv(t *testing.T, name string, env []string, extra ...string) (outcome, report.Result) {
	t.Helper()
	reportPath := filepath.Join(t.TempDir(), "report.json")
	args := append(append([]string{}, extra...), "-o", reportPath, "./testdata/"+name)
	out := gokaijuEnv(t, 90*time.Second, env, args...)
	if out.code != 0 {
		t.Fatalf("gokaiju %v exited %d\nstdout:\n%s\nstderr:\n%s", args, out.code, out.stdout, out.stderr)
	}
	return out, readReport(t, reportPath)
}

func readReport(t *testing.T, path string) report.Result {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r report.Result
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("report is not JSON: %v", err)
	}
	return r
}

// want reads the expected files section of testdata/<name>/want.json.
func want(t *testing.T, name string) []report.File {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name, "want.json"))
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Files []report.File `json:"files"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		t.Fatalf("want.json of %s: %v", name, err)
	}
	return w.Files
}

// assertMatchesWant compares every mutant's file, position, operator and
// status with want.json.
func assertMatchesWant(t *testing.T, name string, got report.Result) {
	t.Helper()
	w := want(t, name)
	if reflect.DeepEqual(got.Files, w) {
		return
	}
	g, _ := json.MarshalIndent(got.Files, "", " ")
	e, _ := json.MarshalIndent(w, "", " ")
	t.Errorf("%s: mutants differ from want.json\ngot:\n%s\nwant:\n%s", name, g, e)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

// statusOf lists every mutant's status keyed by "file:line:column:type".
func statusOf(r report.Result) map[string]string {
	m := map[string]string{}
	for _, f := range r.Files {
		for _, x := range f.Mutations {
			key := fmt.Sprintf("%s:%d:%d:%s", f.Filename, x.Line, x.Column, x.Type)
			m[key] = x.Status
		}
	}
	return m
}

// snapshot reads every file below dir.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func assertUntouched(t *testing.T, name string, before map[string]string) {
	t.Helper()
	if after := snapshot(t, filepath.Join("testdata", name)); !reflect.DeepEqual(before, after) {
		t.Errorf("testdata/%s changed during the run (files added, removed or rewritten)", name)
	}
}

// ownTempDir makes an empty directory to be gokaiju's TMPDIR, and returns it
// with the variable to put in its environment.
func ownTempDir(t *testing.T) (dir, env string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "tmp")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, "TMPDIR=" + dir
}

// assertEmpty fails if dir has anything in it: gokaiju must clean up after
// itself, also what the go command it stopped left in its working directory.
func assertEmpty(t *testing.T, dir, when string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("%s: %d entries left in the temporary directory: %v", when, len(entries), names)
	}
}

// C1, C2: every mutant of testdata/basic is found with the right verdict, all
// five operators have both a KILLED and a LIVED mutant, one embedded build
// does it all, and the sources are not written to.
func TestBasic(t *testing.T) {
	before := snapshot(t, "testdata/basic")
	out, got := mutate(t, "basic")

	assertMatchesWant(t, "basic", got)

	types := []mutant.Type{mutant.ArithmeticBase, mutant.ConditionalsBoundary, mutant.ConditionalsNegation, mutant.IncrementDecrement, mutant.InvertNegatives}
	for _, typ := range types {
		killed, lived := 0, 0
		for _, f := range got.Files {
			for _, m := range f.Mutations {
				if m.Type != string(typ) {
					continue
				}
				switch m.Status {
				case string(mutant.Killed):
					killed++
				case string(mutant.Lived):
					lived++
				}
			}
		}
		if killed == 0 || lived == 0 || killed+lived < 2 {
			t.Errorf("%s: %d killed, %d lived; want both kinds", typ, killed, lived)
		}
	}

	if line := lastLine(out.stdout); line != "builds: 1 embedded + 0 fallback" {
		t.Errorf("last line = %q, want %q", line, "builds: 1 embedded + 0 fallback")
	}
	assertUntouched(t, "basic", before)
}

// C3: mutants in constant expressions are built one by one.
func TestConst(t *testing.T) {
	before := snapshot(t, "testdata/const")
	out, got := mutate(t, "const")
	assertMatchesWant(t, "const", got)
	if got.MutantsKilled != 1 || got.MutantsLived != 1 || got.MutantsTotal != 2 {
		t.Errorf("killed=%d lived=%d total=%d, want 1 1 2", got.MutantsKilled, got.MutantsLived, got.MutantsTotal)
	}
	if line := lastLine(out.stdout); line != "builds: 1 embedded + 2 fallback" {
		t.Errorf("last line = %q, want %q", line, "builds: 1 embedded + 2 fallback")
	}
	assertUntouched(t, "const", before)
}

// C4: mutants that do not compile are NOT VIABLE and stay out of the scores.
func TestNotViable(t *testing.T) {
	_, got := mutate(t, "notviable")
	assertMatchesWant(t, "notviable", got)

	counts := map[string]int{}
	for _, s := range statusOf(got) {
		counts[s]++
	}
	if counts["NOT VIABLE"] != 2 || got.MutantsNotViable != 2 {
		t.Fatalf("not viable: statuses %d, report %d; want 2", counts["NOT VIABLE"], got.MutantsNotViable)
	}
	killed, lived := counts["KILLED"], counts["LIVED"]
	if killed == 0 || lived == 0 {
		t.Fatalf("killed=%d lived=%d; the fixture needs both", killed, lived)
	}
	wantEfficacy := float64(killed) / float64(killed+lived) * 100
	if got.TestEfficacy != wantEfficacy {
		t.Errorf("test_efficacy = %v, want %v (NOT VIABLE is not in the denominator)", got.TestEfficacy, wantEfficacy)
	}
	if got.MutationsCoverage != 100 {
		t.Errorf("mutations_coverage = %v, want 100", got.MutationsCoverage)
	}
	if got.MutantsTotal != killed+lived+2 {
		t.Errorf("mutants_total = %d, want killed+lived+not viable = %d", got.MutantsTotal, killed+lived+2)
	}
}

// loopHelperMarker is in the command line of the helper process that
// testdata/loop's tests start, and in no other: not in gokaiju's arguments
// (./testdata/loop), which a pgrep for the path would match at once.
const loopHelperMarker = "gokaiju-e2e-loop-helper"

// helperProcesses reports whether a helper process of testdata/loop is
// running, that is, whether a test binary of it is running or left something
// behind.
func helperProcesses(t *testing.T) bool {
	t.Helper()
	err := exec.Command("pgrep", "-f", loopHelperMarker).Run()
	if err == nil {
		return true
	}
	// pgrep exits 1 when nothing matches; anything else (it did not start, it
	// failed) says nothing about processes and must not pass for "none".
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false
	}
	t.Fatalf("pgrep failed: %v", err)
	return false
}

// C5: endless loops are timed out within the limit and leave no process.
func TestTimeout(t *testing.T) {
	tmp, tmpEnv := ownTempDir(t)
	began := time.Now()
	_, got := mutateEnv(t, "loop", []string{tmpEnv, "LOOP_GO_HELPER=1"})
	elapsed := time.Since(began)

	assertMatchesWant(t, "loop", got)
	timedOut := 0
	for _, s := range statusOf(got) {
		if s == string(mutant.TimedOut) {
			timedOut++
		}
	}
	if timedOut == 0 {
		t.Error("no TIMED OUT mutant; the fixture needs endless loops")
	}
	if elapsed > 60*time.Second {
		t.Errorf("took %s, want at most 60s", elapsed)
	}
	if helperProcesses(t) {
		t.Error("a helper process of testdata/loop is still running after gokaiju exited")
	}
	// The tests of testdata/loop start `go run` and are stopped while it runs:
	// the go command cannot clean up its working directory then.
	assertEmpty(t, tmp, "after a run with stopped tests")
}

// A mutant that loops for ever in one short test is stopped when that
// test is over its own limit (2 s + 10 times its time alone, about 2 s), not
// when the whole run is over its limit (2 s + 10 times about 2 s). The mutant
// that makes a test slower, but not endless, is not stopped.
//
// The bound on the time is far under what waiting for the limit of the whole
// run would take: that alone is about 20 s, on top of building and measuring.
func TestEarlyTimeout(t *testing.T) {
	began := time.Now()
	_, got := mutate(t, "earlytimeout")
	elapsed := time.Since(began)

	assertMatchesWant(t, "earlytimeout", got)
	if elapsed > 15*time.Second {
		t.Errorf("took %s: the endless mutant was not stopped at the limit of its own test", elapsed)
	}
}

// heavyRuns counts the lines the heavy test of testdata/survivor appended.
func heavyRuns(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// A survivor is confirmed by the tests that can matter to its site, not by
// the whole suite. testdata/survivor has a heavy test (one second) that reaches
// no site; the verdicts are those of the whole suite (the order-dependent test
// that does not pass alone is part of every confirmation, and is the only one
// that detects Total), and the heavy test runs only where the whole suite is
// all that decides: twice while measuring (the whole suite and alone), once
// for the check of the set {TestSetup, TestHeavy} that the mutant of Scale
// failed, and twice for the survivor of the package's initialisation (the
// narrowed set and the whole suite): five times. Confirming every survivor by
// the whole suite adds four runs of it, one for each of the other survivors.
//
// testdata/parallel uses t.Parallel, so its binary has no per-test reach: the
// whole suite confirms, and the verdicts are the same.
func TestSurvivorCheck(t *testing.T) {
	log := filepath.Join(t.TempDir(), "heavy.log")
	_, got := mutateEnv(t, "survivor", []string{"SURVIVOR_LOG=" + log}, "--workers", "1")
	assertMatchesWant(t, "survivor", got)
	if n := heavyRuns(t, log); n > 6 {
		t.Errorf("the heavy test ran %d times, want 5 (nine if every survivor were confirmed by the whole suite)", n)
	}

	_, got = mutate(t, "parallel")
	assertMatchesWant(t, "parallel", got)
}

// A finished run leaves nothing in the temporary directory.
func TestNoTempFilesLeft(t *testing.T) {
	tmp, tmpEnv := ownTempDir(t)
	mutateEnv(t, "basic", []string{tmpEnv})
	assertEmpty(t, tmp, "after a finished run")
}

// C6: mutants no test reaches are NOT COVERED; a constant expression in a
// function that is never entered is not even built.
func TestNotCovered(t *testing.T) {
	out, got := mutate(t, "uncovered")
	assertMatchesWant(t, "uncovered", got)
	if got.MutantsNotCovered != 4 {
		t.Errorf("not covered = %d, want 4 (three in Unused, one in UnusedConst)", got.MutantsNotCovered)
	}
	if line := lastLine(out.stdout); line != "builds: 1 embedded + 0 fallback" {
		t.Errorf("last line = %q; the unreached constant mutant must not be built", line)
	}
}

// C7: a mutant only a test that depends on an earlier test can detect is
// KILLED. The fixture's premise (the test fails alone) is checked first.
func TestOrderDependent(t *testing.T) {
	alone := exec.Command("go", "test", "-count=1", "-run", "^TestTotal$", ".")
	alone.Env = cleanEnv()
	alone.Dir = "testdata/order"
	if err := alone.Run(); err == nil {
		t.Fatal("TestTotal passes alone; the fixture must need TestFill to run first")
	}
	full := exec.Command("go", "test", "-count=1", ".")
	full.Env = cleanEnv()
	full.Dir = "testdata/order"
	if out, err := full.CombinedOutput(); err != nil {
		t.Fatalf("the suite must pass in its normal order: %v\n%s", err, out)
	}

	_, got := mutate(t, "order")
	assertMatchesWant(t, "order", got)
	if got.MutantsKilled != 4 || got.MutantsLived != 0 {
		t.Errorf("killed=%d lived=%d, want 4 0", got.MutantsKilled, got.MutantsLived)
	}
}

// C8: the number of workers does not change any verdict. testdata/shared has
// tests that write a file of a fixed name to their working directory, which is
// what breaks when processes that run at the same time share a directory;
// testdata/basic has no such test.
func TestWorkersAgree(t *testing.T) {
	for _, name := range []string{"basic", "shared"} {
		t.Run(name, func(t *testing.T) {
			_, one := mutate(t, name, "--workers", "1")
			_, eight := mutate(t, name, "--workers", "8")
			if a, b := statusOf(one), statusOf(eight); !reflect.DeepEqual(a, b) {
				t.Errorf("--workers 1 and --workers 8 disagree:\n1: %v\n8: %v", a, b)
			}
			assertMatchesWant(t, name, one)
			assertMatchesWant(t, name, eight)
		})
	}
}

// Test processes that run in parallel must not share a directory: with eight
// workers a failure caused by a neighbour would count as a detected mutant.
// The fixture has several survivors, so several whole-suite reruns are in
// flight at once.
func TestSharedDirectory(t *testing.T) {
	before := snapshot(t, "testdata/shared")
	_, got := mutate(t, "shared", "--workers", "8")
	assertMatchesWant(t, "shared", got)
	if got.MutantsLived < 2 {
		t.Errorf("lived = %d; the fixture needs several survivors", got.MutantsLived)
	}
	assertUntouched(t, "shared", before)
}

// verdict returns the status of the mutant at file:line:column of type typ.
func verdict(t *testing.T, r report.Result, file string, line, column int, typ mutant.Type) string {
	t.Helper()
	key := fmt.Sprintf("%s:%d:%d:%s", file, line, column, typ)
	status, ok := statusOf(r)[key]
	if !ok {
		t.Fatalf("no mutant %s in the report", key)
	}
	return status
}

// The test binaries have the name `go test` gives them (<last element of the
// import path>.test), because code that looks at os.Args[0] sees a difference.
// In testdata/argv0 a mutant of such a condition is invisible to `go test`
// (LIVED) and would be KILLED in a binary with another name.
func TestBinaryName(t *testing.T) {
	_, got := mutate(t, "argv0")
	assertMatchesWant(t, "argv0", got)
	if s := verdict(t, got, "argv0.go", 34, 11, mutant.ConditionalsNegation); s != string(mutant.Lived) {
		t.Errorf("the mutant that depends on os.Args[0] is %s, want LIVED as under go test", s)
	}
}

// The arguments of the test binary have the form `go test` uses: every one a
// -name=value flag. A test selection passed as two words (-test.run PATTERN)
// leaves the pattern as a bare word in os.Args[1:], which testdata/argv0's
// second test rejects; the mutant that exposes os.Args to it is LIVED under
// `go test`.
func TestBinaryArguments(t *testing.T) {
	_, got := mutate(t, "argv0")
	assertMatchesWant(t, "argv0", got)
	if s := verdict(t, got, "argv0.go", 34, 47, mutant.ConditionalsNegation); s != string(mutant.Lived) {
		t.Errorf("the mutant that exposes os.Args[1:] is %s, want LIVED as under go test", s)
	}
}

// C9: tests that fail without a mutant stop the run: exit status 2, a message
// on standard error, no report.
func TestRedBaseline(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "report.json")
	out := gokaiju(t, 60*time.Second, "-o", reportPath, "./testdata/redbaseline")
	if out.code != 2 {
		t.Errorf("exit status = %d, want 2\nstderr:\n%s", out.code, out.stderr)
	}
	if !strings.Contains(out.stderr, "baseline tests fail") {
		t.Errorf("stderr lacks %q:\n%s", "baseline tests fail", out.stderr)
	}
	if _, err := os.Stat(reportPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("report file exists after a baseline failure (stat error: %v)", err)
	}
}

func TestRedBaselineHint(t *testing.T) {
	out := gokaiju(t, 60*time.Second, "./testdata/redbaseline")
	if out.code != 2 || !strings.Contains(out.stderr, "go test -count=1 .") || !strings.Contains(out.stderr, "gokaiju docs show troubleshooting") {
		t.Errorf("baseline failure: exit %d, stderr %q", out.code, out.stderr)
	}
}

func TestUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no package", nil},
		{"only flags", []string{"--workers", "2"}},
		{"unknown flag", []string{"--nope", "./testdata/basic"}},
		{"zero workers", []string{"--workers", "0", "./testdata/basic"}},
		{"bad coefficient", []string{"--timeout-coefficient", "0", "./testdata/basic"}},
		{"missing package", []string{"./testdata/does-not-exist"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := gokaiju(t, 60*time.Second, tt.args...)
			if out.code != 1 {
				t.Errorf("exit status = %d, want 1\nstdout:\n%s\nstderr:\n%s", out.code, out.stdout, out.stderr)
			}
			if out.stderr == "" {
				t.Error("nothing on standard error")
			}
		})
	}
}

// SIGINT stops the run: exit status 1, no report, no process left behind.
func TestInterrupt(t *testing.T) {
	tmp, tmpEnv := ownTempDir(t)
	reportPath := filepath.Join(t.TempDir(), "report.json")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd, _, stderr := startEnv(ctx, []string{tmpEnv, "LOOP_GO_HELPER=1"}, "-o", reportPath, "./testdata/loop")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	// The helper of testdata/loop appears when the first test binary runs; the
	// timed-out mutants keep the run going for seconds after that, so the
	// signal arrives while test binaries are running.
	// The helper is a `go run` of a program that sleeps: when the program
	// runs, the go command has its working directory (the program's
	// executable is in it), which it cannot remove if it is killed.
	deadline := time.Now().Add(30 * time.Second)
	for !helperProcesses(t) || !running(t, "exe/sleeper") {
		if time.Now().After(deadline) {
			t.Fatal("the test binary never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if code := exitCode(t, err); code != 1 {
			t.Errorf("exit status = %d, want 1\nstderr:\n%s", code, stderr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("gokaiju did not stop after SIGINT")
	}
	if _, err := os.Stat(reportPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("report file exists after an interruption (stat error: %v)", err)
	}
	if helperProcesses(t) {
		t.Error("a helper process of testdata/loop is still running after gokaiju exited")
	}
	assertEmpty(t, tmp, "after an interruption while tests run the go command")
}

// running reports whether a process whose command line contains pattern exists.
func running(t *testing.T, pattern string) bool {
	t.Helper()
	err := exec.Command("pgrep", "-f", pattern).Run()
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false
	}
	t.Fatalf("pgrep failed: %v", err)
	return false
}

// An interruption while gokaiju's own go command is building leaves nothing
// either: the go command is stopped before it can remove its working
// directory. The build cache is empty, so that the build takes long enough to
// be caught at work: first the go command, then its compiler.
func TestInterruptDuringBuild(t *testing.T) {
	tmp, tmpEnv := ownTempDir(t)
	cache := filepath.Join(t.TempDir(), "gocache")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd, _, _ := startEnv(ctx, []string{tmpEnv, "GOCACHE=" + cache}, "./testdata/manytests")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	waitFor := func(what, pattern string) {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for !running(t, pattern) {
			if time.Now().After(deadline) {
				t.Fatalf("%s never started", what)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	// Found by the temporary directory they were given, which no other
	// command line has.
	waitFor("the go command of the build", "go test -c.*"+tmp)
	waitFor("its compiler", "compile.*"+tmp)
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("gokaiju did not stop after SIGINT")
	}
	if running(t, tmp) {
		t.Error("a process that works in the temporary directory is still running")
	}
	assertEmpty(t, tmp, "after an interruption while building")
}

// A run that crashes in the middle of a test leaves its working directory as
// it is: the next run must not get that directory. With one worker the
// mutants run one after the other, so the mutant after the crashing one would
// get the crashed run's copy if it were handed on.
func TestCrashedRunLeavesNoDebris(t *testing.T) {
	_, got := mutate(t, "crash", "--workers", "1")
	assertMatchesWant(t, "crash", got)
}

// Tests that pass under go test but fail in the instrumented binary are not a
// baseline failure: exit status 1 (not 2), a message that says so with the
// failing output, no report.
func TestFailureOnlyInInstrumentedBinary(t *testing.T) {
	plain := exec.Command("go", "test", "-count=1", ".")
	plain.Env = cleanEnv()
	plain.Dir = "testdata/embedonly"
	if out, err := plain.CombinedOutput(); err != nil {
		t.Fatalf("the fixture's tests must pass under go test: %v\n%s", err, out)
	}

	reportPath := filepath.Join(t.TempDir(), "report.json")
	out := gokaiju(t, 60*time.Second, "-o", reportPath, "./testdata/embedonly")
	if out.code != 1 {
		t.Errorf("exit status = %d, want 1\nstderr:\n%s", out.code, out.stderr)
	}
	for _, want := range []string{"tests pass", "embedded", "GOKAIJU_MUTANT"} {
		if !strings.Contains(out.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, out.stderr)
		}
	}
	if strings.Contains(out.stderr, "baseline tests fail") {
		t.Errorf("stderr calls it a baseline failure:\n%s", out.stderr)
	}
	if _, err := os.Stat(reportPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("report file exists (stat error: %v)", err)
	}
}

// A package whose tests do not compile is the user's error, reported with the
// compiler's message and not as an internal error of gokaiju.
func TestPackageThatDoesNotBuild(t *testing.T) {
	out := gokaiju(t, 60*time.Second, "./testdata/brokentest")
	if out.code != 1 {
		t.Errorf("exit status = %d, want 1", out.code)
	}
	if strings.Contains(out.stderr, "internal error") {
		t.Errorf("stderr calls it an internal error:\n%s", out.stderr)
	}
	if !strings.Contains(out.stderr, "do not build") || !strings.Contains(out.stderr, "notDefinedAnywhere") {
		t.Errorf("stderr lacks the message and the compiler's text:\n%s", out.stderr)
	}
}

// Files that passing runs leave in their working directory must not reach the
// next run: a copy of the module is lent again only if it looks exactly as it
// did when it was made. testdata/leftover has a test that fails when a file
// of an earlier run is there and one that compares with a file an earlier run
// wrote; with a copy that carried such files into the next run the verdicts
// would depend on which copy a mutant got, that is, on the number of workers.
func TestLeftoverFromPassingRuns(t *testing.T) {
	for _, workers := range []string{"1", "4"} {
		t.Run("workers="+workers, func(t *testing.T) {
			_, got := mutate(t, "leftover", "--workers", workers)
			assertMatchesWant(t, "leftover", got)
		})
	}
}

// With hundreds of tests the list of their names is far longer than what the
// runner keeps of a failing run's output for an error message. All of them
// must be in the table of which tests reach which mutant, the first ones too:
// in testdata/manytests the negation mutant is detected by the first test and
// would hang in the last, which alone does not end. A table without the first
// test narrows the run to the last one and the mutant is TIMED OUT.
func TestManyTests(t *testing.T) {
	_, got := mutate(t, "manytests")
	assertMatchesWant(t, "manytests", got)
}

// A constant expression where a constant is not required (a return value,
// an initialiser, `x := 7 / 2`, a typed `10 * time.Second`) is embedded like any
// other mutant; only the mutants in const declarations and array lengths are
// built one by one. testdata/constembed has four of those and seven embedded
// ones, each kind with a detected and a surviving mutant.
func TestConstEmbedded(t *testing.T) {
	before := snapshot(t, "testdata/constembed")
	out, got := mutate(t, "constembed")
	assertMatchesWant(t, "constembed", got)
	if got.MutantsKilled != 6 || got.MutantsLived != 5 || got.MutantsTotal != 11 {
		t.Errorf("killed=%d lived=%d total=%d, want 6 5 11", got.MutantsKilled, got.MutantsLived, got.MutantsTotal)
	}
	if line := lastLine(out.stdout); line != "builds: 1 embedded + 4 fallback" {
		t.Errorf("last line = %q, want %q", line, "builds: 1 embedded + 4 fallback")
	}
	assertUntouched(t, "constembed", before)
}

// cleanEnv is the environment without the gokaiju variables: the processes
// these tests start must behave the same when the tests run under gokaiju.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, mutant.EnvActive+"=") || strings.HasPrefix(kv, mutant.EnvCover+"=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}
