package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOracleMatches(t *testing.T) {
	for _, tc := range []struct {
		gokaiju, verdict string
		want             bool
	}{
		{"KILLED", "KILLED", true},
		{"KILLED", "LIVED", false},
		{"KILLED", notViable, false},
		{"LIVED", "LIVED", true},
		{"LIVED", "KILLED", false},
		{notViable, notViable, true},
		{notViable, "KILLED", false},
		{notViable, "LIVED", false},
		{"NOT COVERED", "LIVED", true},
		{"NOT COVERED", "KILLED", false},
		{"NOT COVERED", notViable, false},
		{"NOT COVERED", timedOut, false},
		{timedOut, timedOut, true},
		{timedOut, "KILLED", false},
		{timedOut, "LIVED", false},
		{"KILLED", timedOut, false},
		{"CONFLICT", "KILLED", false},
		{"KILLED", cannotApply, false},
	} {
		if got := oracleMatches(tc.gokaiju, tc.verdict); got != tc.want {
			t.Errorf("oracleMatches(%q, %q) = %v, want %v", tc.gokaiju, tc.verdict, got, tc.want)
		}
	}
}

func TestOracleTimeout(t *testing.T) {
	for _, tc := range []struct{ base, want time.Duration }{
		{0, 5 * time.Second},
		{1500 * time.Millisecond, 20 * time.Second},
		{2 * time.Second, 25 * time.Second},
		{2100 * time.Millisecond, 26 * time.Second},
	} {
		if got := oracleTimeout(tc.base); got != tc.want {
			t.Errorf("oracleTimeout(%v) = %v, want %v", tc.base, got, tc.want)
		}
	}
}

func TestCountOracle(t *testing.T) {
	rs := []OracleResult{
		{Gokaiju: "KILLED", Verdict: "KILLED"},
		{Gokaiju: "NOT COVERED", Verdict: "LIVED"},
		{Gokaiju: "NOT COVERED", Verdict: "KILLED"},
		{Gokaiju: "LIVED", Verdict: unstable},
		{Gokaiju: "KILLED", Verdict: cannotApply},
	}
	got := countOracle(rs)
	if got != (oracleCounts{Checked: 5, Unstable: 1, Mismatches: 2}) {
		t.Errorf("counts = %+v", got)
	}
}

const oracleSource = "package a\n\nvar a = 1\nvar x=a+1\nvar y=a*2\n"

// mutatedSource reads the file an overlay maps the original to.
func mutatedSource(t *testing.T, overlay string) string {
	t.Helper()
	data, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	var o struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &o); err != nil {
		t.Fatal(err)
	}
	for _, to := range o.Replace {
		src, err := os.ReadFile(to)
		if err != nil {
			t.Fatal(err)
		}
		return string(src)
	}
	t.Fatal("empty overlay")
	return ""
}

func TestCheckMutantRetriesOnDisagreement(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.go", oracleSource)
	k := key{"a.go", 4, 8, "ARITHMETIC_BASE"}
	var calls int
	flaky := func(d, pkg, overlay string) (Outcome, error) {
		calls++
		if calls == 1 { // the first run passes, the three repeats all fail
			return outcomePass, nil
		}
		return outcomeFail, nil
	}
	r, err := checkMutant(k, "KILLED", dir, ".", flaky, 1)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 4 || !r.Retried || r.Verdict != unstable || r.mismatch() {
		t.Errorf("calls=%d result=%+v", calls, r)
	}

	// A disagreement that holds on the repeats is a mismatch.
	calls = 0
	r, err = checkMutant(k, "KILLED", dir, ".", func(string, string, string) (Outcome, error) { calls++; return outcomePass, nil }, 1)
	if err != nil || calls != 4 || !r.Retried || r.Verdict != "LIVED" || !r.mismatch() {
		t.Errorf("calls=%d result=%+v err=%v", calls, r, err)
	}

	// An agreeing first run is not repeated.
	calls = 0
	r, err = checkMutant(k, "KILLED", dir, ".", func(string, string, string) (Outcome, error) { calls++; return outcomeFail, nil }, 1)
	if err != nil || calls != 1 || r.Retried || r.mismatch() {
		t.Errorf("calls=%d result=%+v err=%v", calls, r, err)
	}

	// A split repeat is unstable and not a mismatch.
	calls = 0
	split := func(string, string, string) (Outcome, error) {
		calls++
		if calls%2 == 0 {
			return outcomePass, nil
		}
		return outcomeFail, nil
	}
	r, err = checkMutant(k, "LIVED", dir, ".", split, 1)
	if err != nil || r.Verdict != unstable || r.mismatch() {
		t.Errorf("result=%+v err=%v", r, err)
	}

	// A mutation that cannot be applied is a mismatch, not an error.
	r, err = checkMutant(key{"a.go", 4, 9, "ARITHMETIC_BASE"}, "KILLED", dir, ".", flaky, 1)
	if err != nil || r.Verdict != cannotApply || !r.mismatch() || r.Detail == "" {
		t.Errorf("result=%+v err=%v", r, err)
	}
}

func oracleArgs(dir, ref string) []string {
	return []string{"oracle", "-dir", dir, "-pkg", ".", "-ref", "gokaiju=" + ref}
}

func TestRunOracle(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.go", oracleSource)
	ref := write(t, dir, "ref.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"KILLED","line":4,"column":8},
	 {"type":"ARITHMETIC_BASE","status":"NOT COVERED","line":5,"column":8}]}]}`)
	var limit time.Duration
	factory := func(timeout time.Duration) testRunner {
		if timeout > 0 {
			limit = timeout
		}
		return func(d, pkg, overlay string) (Outcome, error) {
			switch {
			case overlay == "":
				return outcomePass, nil
			case strings.Contains(mutatedSource(t, overlay), "a-1"):
				return outcomeFail, nil
			}
			return outcomePass, nil
		}
	}
	outFile := dir + "/oracle.txt"
	var out, errb bytes.Buffer
	code := run(append(oracleArgs(dir, ref), "-out", outFile), &out, &errb, factory)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q, stdout %q", code, errb.String(), out.String())
	}
	if limit < 5*time.Second {
		t.Errorf("time limit = %v, want at least 5s", limit)
	}
	for _, want := range []string{"oracle_checked: 2\n", "oracle_unstable: 0\n", "oracle_mismatches: 0\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if data, err := os.ReadFile(outFile); err != nil || string(data) != out.String() {
		t.Errorf("oracle.txt = %q, %v", data, err)
	}
}

func TestRunOracleMismatch(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.go", oracleSource)
	// gokaiju says NOT COVERED for a mutant the tests kill.
	ref := write(t, dir, "ref.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"NOT COVERED","line":4,"column":8}]}]}`)
	kill := func(d, pkg, overlay string) (Outcome, error) {
		if overlay == "" {
			return outcomePass, nil
		}
		return outcomeFail, nil
	}
	var out, errb bytes.Buffer
	code := run(oracleArgs(dir, ref), &out, &errb, fixed(kill))
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, errb.String())
	}
	for _, want := range []string{
		"oracle_mismatches: 1\n",
		"ORACLE MISMATCH a.go:4:8 ARITHMETIC_BASE  gokaiju=NOT COVERED oracle=KILLED",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRunOracleBaselineMustPass(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.go", oracleSource)
	ref := write(t, dir, "ref.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"KILLED","line":4,"column":8}]}]}`)
	var out, errb bytes.Buffer
	code := run(oracleArgs(dir, ref), &out, &errb, fixed(func(string, string, string) (Outcome, error) { return outcomeFail, nil }))
	if code != 2 || !strings.Contains(errb.String(), "do not pass") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}
