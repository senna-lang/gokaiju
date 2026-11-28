package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// histFourEight is a valid observation at a.go:4:8, the only mutation site in moduleDir.
var histFourEight = observation{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE", Outcomes: []Outcome{outcomeFail}}

// histContext returns the context identity of the module at dir with package ".".
func histContext(t *testing.T, dir string) historyContext {
	t.Helper()
	ctx, err := currentContext(dir, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// evidenceJSON encodes an evidence file with the given context and observations.
func evidenceJSON(t *testing.T, ctx historyContext, obs ...observation) string {
	t.Helper()
	data, err := json.Marshal(evidenceFile{Version: historyVersion, Context: ctx, Observations: obs})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// neverRun fails the test if a history subcommand starts a test run.
func neverRun(t *testing.T) runnerFactory {
	return func(time.Duration) testRunner {
		return func(string, string, string) (Outcome, error) {
			t.Error("history subcommand started a test run")
			return outcomeFail, nil
		}
	}
}

func TestHistoryKeepsMixedOutcomes(t *testing.T) {
	mod := moduleDir(t)
	file := filepath.Join(t.TempDir(), "history.json")
	k := key{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE"}

	store, err := openHistory(file, mod, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if prior := store.observe(k, []Outcome{outcomePass, outcomeFail}); len(prior) != 0 {
		t.Fatalf("first observe returned prior %v, want none", prior)
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}

	reopened, err := openHistory(file, mod, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	fail3 := []Outcome{outcomeFail, outcomeFail, outcomeFail}
	prior := reopened.observe(k, fail3)
	if got := joinOutcomes(prior); got != "PASS,FAIL" {
		t.Fatalf("prior = %q, want PASS,FAIL", got)
	}
	if got := decide(fail3, prior); got != unstable {
		t.Fatalf("verdict = %q, want %q", got, unstable)
	}
}

func TestDecidePriorOutcomes(t *testing.T) {
	pass3 := []Outcome{outcomePass, outcomePass, outcomePass}
	fail3 := []Outcome{outcomeFail, outcomeFail, outcomeFail}
	cases := []struct {
		name  string
		runs  []Outcome
		prior []Outcome
		want  string
	}{
		{"stable kill without history", fail3, nil, "KILLED"},
		{"stable survival without history", pass3, nil, "LIVED"},
		{"survival runs against prior kill", pass3, []Outcome{outcomeFail}, unstable},
		{"survival runs against prior survival", pass3, []Outcome{outcomePass}, "LIVED"},
		{"kill runs against mixed history", fail3, []Outcome{outcomePass, outcomeFail}, unstable},
		{"kill runs against stable kill history", fail3, []Outcome{outcomeFail, outcomeFail}, "KILLED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decide(tc.runs, tc.prior); got != tc.want {
				t.Errorf("decide(%v, %v) = %q, want %q", tc.runs, tc.prior, got, tc.want)
			}
		})
	}
}

func TestHistoryContextSeparatesTimeLimits(t *testing.T) {
	mod := moduleDir(t)
	none, err := currentContext(mod, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	limited, err := currentContext(mod, ".", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if none.id() == limited.id() {
		t.Error("a time limit did not change the context identity")
	}
}

func TestHistoryContextSeparatesInputs(t *testing.T) {
	mod := moduleDir(t)
	file := filepath.Join(t.TempDir(), "history.json")
	k := key{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE"}

	t.Setenv("GOMAXPROCS", "1")
	store, err := openHistory(file, mod, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	store.observe(k, []Outcome{outcomeFail})
	if err := store.save(); err != nil {
		t.Fatal(err)
	}

	recalledCount := func(dir, pkg string) int {
		t.Helper()
		s, err := openHistory(file, dir, pkg, 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(s.recalled(k))
	}
	if n := recalledCount(mod, "."); n != 1 {
		t.Fatalf("same context recalled %d outcomes, want 1", n)
	}

	t.Setenv("GOMAXPROCS", "2")
	if n := recalledCount(mod, "."); n != 0 {
		t.Errorf("changed GOMAXPROCS recalled %d outcomes, want 0", n)
	}

	t.Setenv("GOMAXPROCS", "1")
	if n := recalledCount(mod, "./sub"); n != 0 {
		t.Errorf("changed package recalled %d outcomes, want 0", n)
	}

	write(t, mod, "a.go", "package a\n\nvar a = 2\nvar x=a+1\n")
	if n := recalledCount(mod, "."); n != 0 {
		t.Errorf("changed source recalled %d outcomes, want 0", n)
	}
}

func TestHistoryImportIsIdempotent(t *testing.T) {
	mod := moduleDir(t)
	dir := t.TempDir()
	hist := filepath.Join(dir, "history.json")
	ev := write(t, dir, "evidence.json", evidenceJSON(t, histContext(t, mod), histFourEight))
	args := []string{"history-import", "-dir", mod, "-pkg", ".", "-history", hist, "-evidence", ev}
	const want = "history_observations: 1\nhistory_mutants: 1\n"

	var out, errb bytes.Buffer
	if code := run(args, &out, &errb, neverRun(t)); code != 0 {
		t.Fatalf("first import exit %d, stderr %q", code, errb.String())
	}
	if out.String() != want {
		t.Fatalf("first import stdout = %q, want %q", out.String(), want)
	}
	first, err := os.ReadFile(hist)
	if err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errb.Reset()
	if code := run(args, &out, &errb, neverRun(t)); code != 0 {
		t.Fatalf("second import exit %d, stderr %q", code, errb.String())
	}
	if out.String() != want {
		t.Fatalf("second import stdout = %q, want %q", out.String(), want)
	}
	second, err := os.ReadFile(hist)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("re-import changed history:\n%s\n---\n%s", first, second)
	}
}

func TestHistoryImportRejectsBadEvidence(t *testing.T) {
	mod := moduleDir(t)
	dir := t.TempDir()
	hist := filepath.Join(dir, "history.json")
	ctx := histContext(t, mod)
	otherPkg := ctx
	otherPkg.Package = "./other"
	ctxJSON, err := json.Marshal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	badSite := observation{File: "a.go", Line: 4, Column: 9, Type: "ARITHMETIC_BASE", Outcomes: []Outcome{outcomeFail}}
	cases := []struct {
		name     string
		evidence string
	}{
		{"site is not a mutation", evidenceJSON(t, ctx, badSite)},
		{"unknown mutation type", evidenceJSON(t, ctx, observation{File: "a.go", Line: 4, Column: 8, Type: "NOPE", Outcomes: []Outcome{outcomeFail}})},
		{"invalid outcome", evidenceJSON(t, ctx, observation{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE", Outcomes: []Outcome{"MAYBE"}})},
		{"duplicate outcome", evidenceJSON(t, ctx, observation{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE", Outcomes: []Outcome{outcomeFail, outcomeFail}})},
		{"no outcomes", evidenceJSON(t, ctx, observation{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE"})},
		{"missing source file", evidenceJSON(t, ctx, observation{File: "missing.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE", Outcomes: []Outcome{outcomeFail}})},
		{"path escapes module", evidenceJSON(t, ctx, observation{File: "../a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE", Outcomes: []Outcome{outcomeFail}})},
		{"context of another package", evidenceJSON(t, otherPkg, histFourEight)},
		{"duplicate observation", evidenceJSON(t, ctx, histFourEight, histFourEight)},
		{"valid then invalid", evidenceJSON(t, ctx, histFourEight, badSite)},
		{"unknown field", fmt.Sprintf(`{"version":1,"context":%s,"observations":[],"extra":true}`, ctxJSON)},
		{"malformed JSON", `{`},
		{"unsupported version", fmt.Sprintf(`{"version":2,"context":%s,"observations":[]}`, ctxJSON)},
	}

	// Seed a valid history so that every rejected import must leave it unchanged.
	seed := write(t, dir, "seed.json", evidenceJSON(t, ctx, histFourEight))
	var seedOut, seedErr bytes.Buffer
	if code := run([]string{"history-import", "-dir", mod, "-pkg", ".", "-history", hist, "-evidence", seed}, &seedOut, &seedErr, neverRun(t)); code != 0 {
		t.Fatalf("seed import exit %d, stderr %q", code, seedErr.String())
	}
	before, err := os.ReadFile(hist)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := write(t, dir, "evidence.json", tc.evidence)
			var out, errb bytes.Buffer
			args := []string{"history-import", "-dir", mod, "-pkg", ".", "-history", hist, "-evidence", ev}
			if code := run(args, &out, &errb, neverRun(t)); code != 2 {
				t.Fatalf("exit %d, want 2; stdout %q", code, out.String())
			}
			if errb.Len() == 0 {
				t.Error("rejected import wrote nothing to stderr")
			}
			after, err := os.ReadFile(hist)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("rejected import changed history:\n%s", after)
			}
		})
	}
}

func TestHistoryRejectsBadHistoryFile(t *testing.T) {
	mod := moduleDir(t)
	dir := t.TempDir()
	ev := write(t, dir, "evidence.json", evidenceJSON(t, histContext(t, mod), histFourEight))
	for _, content := range []string{"not json", `{"version":2,"buckets":[]}`} {
		t.Run(content, func(t *testing.T) {
			hist := write(t, dir, "history.json", content)
			var out, errb bytes.Buffer
			args := []string{"history-import", "-dir", mod, "-pkg", ".", "-history", hist, "-evidence", ev}
			if code := run(args, &out, &errb, neverRun(t)); code != 2 {
				t.Fatalf("exit %d, want 2; stdout %q", code, out.String())
			}
			data, err := os.ReadFile(hist)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != content {
				t.Errorf("rejected history file was rewritten as %q", data)
			}
		})
	}
}

func TestHistoryPathInsideModuleRejected(t *testing.T) {
	mod := moduleDir(t)
	// The placeholder is valid, so the only reason to reject it is its location.
	inside := write(t, mod, "history.json", `{"version":1,"buckets":[]}`)
	if _, err := openHistory(inside, mod, ".", 0); err == nil {
		t.Error("history file inside the module was accepted")
	}

	ctx := histContext(t, mod)
	ev := write(t, mod, "evidence.json", evidenceJSON(t, ctx, histFourEight))
	var out, errb bytes.Buffer
	args := []string{"history-import", "-dir", mod, "-pkg", ".", "-history", filepath.Join(t.TempDir(), "history.json"), "-evidence", ev}
	if code := run(args, &out, &errb, neverRun(t)); code != 2 {
		t.Errorf("evidence inside the module: exit %d, want 2; stderr %q", code, errb.String())
	}
}

func TestHistoryContextCommand(t *testing.T) {
	mod := moduleDir(t)
	var out, errb bytes.Buffer
	if code := run([]string{"history-context", "-dir", mod, "-pkg", "."}, &out, &errb, neverRun(t)); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if strings.Contains(out.String(), mod) {
		t.Errorf("context output contains an absolute path: %s", out.String())
	}
	var got historyContext
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("context output is not JSON: %v\n%s", err, out.String())
	}
	if got.Package != "." {
		t.Errorf("package = %q, want %q", got.Package, ".")
	}
	if got.id() != histContext(t, mod).id() {
		t.Errorf("context id %s differs from the in-process context", got.id())
	}

	var out2, errb2 bytes.Buffer
	if code := run([]string{"history-context", "-dir", mod}, &out2, &errb2, neverRun(t)); code != 2 {
		t.Errorf("missing -pkg: exit %d, want 2; stderr %q", code, errb2.String())
	}
}

func TestRunCompareKeepsHistoryUnstable(t *testing.T) {
	mod := moduleDir(t)
	dir := t.TempDir()
	ref := write(t, dir, "ref.json", refJSON)
	other := write(t, dir, "other.json", otherJSON)
	hist := filepath.Join(dir, "history.json")
	k := key{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE"}

	store, err := openHistory(hist, mod, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	store.observe(k, []Outcome{outcomePass, outcomeFail})
	if err := store.save(); err != nil {
		t.Fatal(err)
	}

	always := func(string, string, string) (Outcome, error) { return outcomeFail, nil }
	args := []string{
		"compare", "-dir", mod, "-pkg", ".", "-out", filepath.Join(dir, "compare.txt"),
		"-ref", "gokaiju=" + ref, "-other", "gremlins=" + other, "-other", "gomutants=" + other,
		"-history", hist,
	}
	var stdout, errb bytes.Buffer
	if code := run(args, &stdout, &errb, fixed(always)); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	want := "ARBITRATED a.go:4:8 ARITHMETIC_BASE  gokaiju=LIVED gomutants=KILLED gremlins=KILLED  verdict=" +
		unstable + "  runs=FAIL,FAIL,FAIL  history=PASS,FAIL\n"
	if !strings.Contains(stdout.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, stdout.String())
	}
}

func TestRunOracleHistoryKeepsUnstable(t *testing.T) {
	mod := t.TempDir()
	write(t, mod, "a.go", oracleSource)
	ref := write(t, mod, "ref.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"KILLED","line":4,"column":8}]}]}`)
	hist := filepath.Join(t.TempDir(), "history.json")
	k := key{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE"}

	// The mutants pass where the reference says KILLED, so the oracle reports a
	// mismatch and records PASS. The oracle measures its own time limit, so the
	// limit is read from the runner factory calls rather than assumed.
	var limits []time.Duration
	passing := func(timeout time.Duration) testRunner {
		limits = append(limits, timeout)
		return mutantsGive(outcomePass)(timeout)
	}
	code, out := oracleRun(t, mod, ref, hist, passing)
	if code != 1 || !strings.Contains(out, "oracle_mismatches: 1\n") {
		t.Fatalf("seeding run: exit %d, output:\n%s", code, out)
	}
	var mutated []time.Duration
	for _, d := range limits {
		if d > 0 {
			mutated = append(mutated, d)
		}
	}
	if len(mutated) != 1 {
		t.Fatalf("runner factory calls had time limits %v, want one positive limit", limits)
	}
	timeout := mutated[0]

	// The PASS sits in the bucket of the oracle's time limit and is invisible
	// under any other limit.
	store, err := openHistory(hist, mod, ".", timeout)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.recalled(k); !slices.Equal(got, []Outcome{outcomePass}) {
		t.Fatalf("recorded %v under time limit %s, want [PASS]", got, timeout)
	}
	other, err := openHistory(hist, mod, ".", timeout+time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := other.recalled(k); len(got) != 0 {
		t.Errorf("time limit %s sees %v recorded under %s", timeout+time.Second, got, timeout)
	}

	// A second run cannot be replayed through the oracle here: it measures its
	// own baseline, so its time limit can differ from this one by a whole second.
	// Instead a later sighting of the mutant, killed this time, goes through the
	// same store and the same decide the oracle uses.
	runs := []Outcome{outcomeFail, outcomeFail, outcomeFail}
	prior := store.observe(k, runs)
	if !slices.Equal(prior, []Outcome{outcomePass}) {
		t.Fatalf("prior outcomes %v, want [PASS]", prior)
	}
	if got := decide(runs, prior); got != unstable {
		t.Errorf("verdict %s, want %s", got, unstable)
	}

	// The record of the sighting persists with both outcomes under the same limit.
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openHistory(hist, mod, ".", timeout)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.recalled(k); !slices.Equal(got, []Outcome{outcomePass, outcomeFail}) {
		t.Errorf("reopened history %v, want [PASS FAIL]", got)
	}
}

// TestRunOracleIgnoresOtherTimeLimits seeds the history with failures from an
// ordinary compare run, which has no time limit. The oracle runs its mutants
// under a limit, a different context, so those failures must not make the
// verdict UNSTABLE.
func TestRunOracleIgnoresOtherTimeLimits(t *testing.T) {
	mod := t.TempDir()
	write(t, mod, "a.go", oracleSource)
	ref := write(t, mod, "ref.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"LIVED","line":4,"column":8}]}]}`)
	hist := filepath.Join(t.TempDir(), "history.json")
	k := key{File: "a.go", Line: 4, Column: 8, Type: "ARITHMETIC_BASE"}

	store, err := openHistory(hist, mod, ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	store.observe(k, []Outcome{outcomeFail, outcomeFail, outcomeFail})
	if err := store.save(); err != nil {
		t.Fatal(err)
	}

	code, out := oracleRun(t, mod, ref, hist, mutantsGive(outcomePass))
	if code != 0 {
		t.Fatalf("exit %d, output:\n%s", code, out)
	}
	for _, want := range []string{"oracle_unstable: 0\n", "oracle_mismatches: 0\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "history=") {
		t.Errorf("oracle used history from another time limit:\n%s", out)
	}
}

// mutantsGive returns a runner factory whose unmutated tests pass and whose
// mutated runs all give outcome, whatever the time limit.
func mutantsGive(outcome Outcome) runnerFactory {
	return func(time.Duration) testRunner {
		return func(dir, pkg, overlay string) (Outcome, error) {
			if overlay == "" {
				return outcomePass, nil
			}
			return outcome, nil
		}
	}
}

// oracleRun runs the oracle on mod against ref with the history file hist. It
// returns the exit code and the report; exit 2 is a setup error and fails the test.
func oracleRun(t *testing.T, mod, ref, hist string, factory runnerFactory) (int, string) {
	t.Helper()
	args := []string{"oracle", "-dir", mod, "-pkg", ".", "-ref", "gokaiju=" + ref, "-history", hist}
	var out, errb bytes.Buffer
	code := run(args, &out, &errb, factory)
	if code == 2 {
		t.Fatalf("setup error: %s", errb.String())
	}
	return code, out.String()
}
