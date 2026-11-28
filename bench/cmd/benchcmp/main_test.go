package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const refJSON = `{"go_module":"example.com/m","files":[
 {"file_name":"a.go","mutations":[
  {"type":"CONDITIONALS_NEGATION","status":"KILLED","line":3,"column":5},
  {"type":"ARITHMETIC_BASE","status":"LIVED","line":4,"column":8},
  {"type":"ARITHMETIC_BASE","status":"KILLED","line":9,"column":2},
  {"type":"INVERT_NEGATIVES","status":"NOT COVERED","line":10,"column":2}]}]}`

// The other tool writes "./" and module-prefixed names, lower-case-free
// statuses with underscores, and differs on one verdict.
const otherJSON = `{"go_module":"example.com/m","files":[
 {"file_name":"./a.go","mutations":[
  {"type":"CONDITIONALS_NEGATION","status":"KILLED","line":3,"column":5},
  {"type":"ARITHMETIC_BASE","status":"KILLED","line":4,"column":8},
  {"type":"INVERT_NEGATIVES","status":"KILLED","line":10,"column":2},
  {"type":"INCREMENT_DECREMENT","status":"LIVED","line":12,"column":1}]},
 {"file_name":"example.com/m/b.go","mutations":[
  {"type":"ARITHMETIC_BASE","status":"NOT_COVERED","line":1,"column":1}]}]}`

func TestCompareSets(t *testing.T) {
	ref, err := parseSet([]byte(refJSON), ".")
	if err != nil {
		t.Fatal(err)
	}
	other, err := parseSet([]byte(otherJSON), ".")
	if err != nil {
		t.Fatal(err)
	}
	c := compareSets(ref, other)
	if c.Matched != 2 {
		t.Errorf("Matched = %d, want 2", c.Matched)
	}
	if len(c.Mismatches) != 1 || c.Mismatches[0].Key.Line != 4 || c.Mismatches[0].Ref != "LIVED" || c.Mismatches[0].Other != "KILLED" {
		t.Errorf("Mismatches = %+v, want only a.go:4", c.Mismatches)
	}
	if c.Undecided != 1 { // INVERT_NEGATIVES at a.go:10 is NOT COVERED in ref
		t.Errorf("Undecided = %d, want 1", c.Undecided)
	}
	if len(c.OnlyRef) != 1 || c.OnlyRef[0].Line != 9 {
		t.Errorf("OnlyRef = %+v, want a.go:9", c.OnlyRef)
	}
	if len(c.OnlyOther) != 2 {
		t.Errorf("OnlyOther = %+v, want a.go:12 and b.go:1", c.OnlyOther)
	}
}

func TestDuplicateKeys(t *testing.T) {
	set, err := parseSet([]byte(`{"files":[{"file_name":"a.go","mutations":[
	 {"type":"X","status":"KILLED","line":1,"column":1},
	 {"type":"X","status":"LIVED","line":1,"column":1},
	 {"type":"Y","status":"KILLED","line":1,"column":1},
	 {"type":"Y","status":"KILLED","line":1,"column":1}]}]}`), ".")
	if err != nil {
		t.Fatal(err)
	}
	if set.Dups != 2 {
		t.Errorf("Dups = %d, want 2", set.Dups)
	}
	if got := set.Status[key{"a.go", 1, 1, "X"}]; got != conflict {
		t.Errorf("X status = %q, want %q", got, conflict)
	}
	if got := set.Status[key{"a.go", 1, 1, "Y"}]; got != "KILLED" {
		t.Errorf("Y status = %q, want KILLED", got)
	}
}

// fixed makes a runnerFactory that ignores the time limit.
func fixed(r testRunner) runnerFactory {
	return func(time.Duration) testRunner { return r }
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// moduleDir writes a source file whose operators match refJSON/otherJSON:
// a.go:4:8 is the `+` in `var x=a+1`.
func moduleDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "a.go", "package a\n\nvar a = 1\nvar x=a+1\n")
	return dir
}

func TestRunCompare(t *testing.T) {
	dir := t.TempDir()
	ref := write(t, dir, "ref.json", refJSON)
	other := write(t, dir, "other.json", otherJSON)
	mod := moduleDir(t)
	out := filepath.Join(dir, "arbitration.txt")
	var calls int
	runTests := func(d, pkg, overlay string) (Outcome, error) {
		calls++
		return outcomeFail, nil // every run kills the mutant: gokaiju (LIVED) is wrong
	}
	var stdout, errb bytes.Buffer
	args := []string{"compare", "-dir", mod, "-pkg", ".", "-out", out,
		"-ref", "gokaiju=" + ref, "-other", "gremlins=" + other, "-other", "gomutants=" + other}
	code := run(args, &stdout, &errb, fixed(runTests))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if calls != 3 {
		t.Errorf("go test ran %d times, want 3 (one mutant, deduplicated across tools)", calls)
	}
	for _, want := range []string{
		"arbitrated: 1\n", "unstable: 0\n",
		"other_tool_wrong_gremlins: 0\n", "other_tool_wrong_gomutants: 0\n", "other_tool_wrong: 0\n",
		"verdict_mismatches: 1\n",
		"ARBITRATED a.go:4:8 ARITHMETIC_BASE  gokaiju=LIVED gomutants=KILLED gremlins=KILLED  verdict=KILLED  runs=FAIL,FAIL,FAIL\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, stdout.String())
		}
	}
	data, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(data), "verdict=KILLED") {
		t.Errorf("arbitration file = %q, %v", data, err)
	}
}

func TestRunCompareNoOverlapFails(t *testing.T) {
	dir := t.TempDir()
	ref := write(t, dir, "ref.json", refJSON)
	other := write(t, dir, "other.json", `{"files":[{"file_name":"z.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"KILLED","line":1,"column":1}]}]}`)
	runTests := func(string, string, string) (Outcome, error) {
		t.Error("nothing should be arbitrated")
		return outcomePass, nil
	}
	var out, errb bytes.Buffer
	code := run([]string{"compare", "-dir", moduleDir(t), "-pkg", ".", "-ref", "gokaiju=" + ref, "-other", "gremlins=" + other}, &out, &errb, fixed(runTests))
	if code != 1 {
		t.Fatalf("exit %d, want 1; stdout:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "verdict_mismatches: 0\n") || !strings.Contains(errb.String(), "no mutant") {
		t.Errorf("unexpected output:\n%s\nstderr: %s", out.String(), errb.String())
	}
}

func TestRunCompareArbitrationError(t *testing.T) {
	dir := t.TempDir()
	// Both reports put the mutant at a.go:4:9, where there is no operator.
	ref := write(t, dir, "ref.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"LIVED","line":4,"column":9}]}]}`)
	other := write(t, dir, "other.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"ARITHMETIC_BASE","status":"KILLED","line":4,"column":9}]}]}`)
	runTests := func(string, string, string) (Outcome, error) {
		t.Error("go test must not run for a mutation that cannot be applied")
		return outcomePass, nil
	}
	var out, errb bytes.Buffer
	code := run([]string{"compare", "-dir", moduleDir(t), "-pkg", ".", "-ref", "gokaiju=" + ref, "-other", "gremlins=" + other}, &out, &errb, fixed(runTests))
	if code != 2 || !strings.Contains(errb.String(), "no operator") {
		t.Errorf("exit %d, stderr %q; want 2 and a 'no operator' error", code, errb.String())
	}
}

func TestMedian(t *testing.T) {
	if got := median([]float64{9, 1, 5}); got != 5 {
		t.Errorf("odd median = %v, want 5", got)
	}
	if got := median([]float64{4, 1, 3, 2}); got != 2.5 {
		t.Errorf("even median = %v, want 2.5", got)
	}
	dir := t.TempDir()
	p := write(t, dir, "t.txt", "12.5\n10.25\n11\n")
	var out, errb bytes.Buffer
	if code := run([]string{"median", p}, &out, &errb, nil); code != 0 || out.String() != "11.000\n" {
		t.Errorf("median cmd = %d %q %q", code, out.String(), errb.String())
	}
}

func TestEnoughDecided(t *testing.T) {
	for _, tc := range []struct {
		decided, total, notCovered int
		want                       bool
	}{
		{80, 123, 26, true}, // gremlins uuid, coefficient 10
		{1, 123, 26, false}, // gremlins uuid, default coefficient
		{0, 0, 0, true},     // nothing to decide
		{50, 100, 0, true},  // exactly half
		{49, 100, 0, false}, // just under half
		{10, 100, 80, true}, // NOT COVERED leaves out of the base
		{9, 100, 80, false},
	} {
		if got := enoughDecided(tc.decided, tc.total, tc.notCovered); got != tc.want {
			t.Errorf("enoughDecided(%d, %d, %d) = %v, want %v", tc.decided, tc.total, tc.notCovered, got, tc.want)
		}
	}
}

func TestCountDecided(t *testing.T) {
	set, err := parseSet([]byte(`{"files":[{"file_name":"a.go","mutations":[
	 {"type":"X","status":"KILLED","line":1,"column":1},
	 {"type":"X","status":"LIVED","line":2,"column":1},
	 {"type":"X","status":"NOT COVERED","line":3,"column":1},
	 {"type":"X","status":"TIMED OUT","line":4,"column":1},
	 {"type":"X","status":"NOT VIABLE","line":5,"column":1}]}]}`), ".")
	if err != nil {
		t.Fatal(err)
	}
	if d, n, c := countDecided(set); d != 2 || n != 5 || c != 1 {
		t.Errorf("countDecided = %d, %d, %d; want 2, 5, 1", d, n, c)
	}
}

func TestRunCompareReportsInsufficientTool(t *testing.T) {
	dir := t.TempDir()
	ref := write(t, dir, "ref.json", refJSON)
	// The other tool timed out on everything but one mutant.
	other := write(t, dir, "other.json", `{"files":[{"file_name":"a.go","mutations":[
	 {"type":"CONDITIONALS_NEGATION","status":"KILLED","line":3,"column":5},
	 {"type":"ARITHMETIC_BASE","status":"TIMED OUT","line":4,"column":8},
	 {"type":"ARITHMETIC_BASE","status":"TIMED OUT","line":9,"column":2},
	 {"type":"INVERT_NEGATIVES","status":"TIMED OUT","line":10,"column":2}]}]}`)
	var out, errb bytes.Buffer
	code := run([]string{"compare", "-dir", moduleDir(t), "-pkg", ".", "-ref", "gokaiju=" + ref, "-other", "gremlins=" + other}, &out, &errb,
		fixed(func(string, string, string) (Outcome, error) { return outcomeFail, nil }))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, want := range []string{"decided_gremlins: 1 of 4\n", "insufficient_gremlins: 1 of 4\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// gremlins runs inside the package directory, so it names files relative to
// it; gokaiju names them module-relative. Both must load to the same keys for a
// package other than the module root.
const gremlinsPkgJSON = `{"go_module":"github.com/senna-lang/gokaiju","files":[{"file_name":"report.go","mutations":[
 {"type":"ARITHMETIC_BASE","status":"KILLED","line":3,"column":5},
 {"type":"CONDITIONALS_NEGATION","status":"LIVED","line":7,"column":2}]}]}`

const gokaijuPkgJSON = `{"go_module":"github.com/senna-lang/gokaiju","files":[{"file_name":"internal/report/report.go","mutations":[
 {"type":"ARITHMETIC_BASE","status":"KILLED","line":3,"column":5},
 {"type":"CONDITIONALS_NEGATION","status":"LIVED","line":7,"column":2}]}]}`

func TestLoadSetKeysPackageReportsModuleRelative(t *testing.T) {
	dir := t.TempDir()
	gremlins := write(t, dir, "gremlins.json", gremlinsPkgJSON)
	gokaiju := write(t, dir, "gokaiju.json", gokaijuPkgJSON)
	want := map[key]string{
		{"internal/report/report.go", 3, 5, "ARITHMETIC_BASE"}:       "KILLED",
		{"internal/report/report.go", 7, 2, "CONDITIONALS_NEGATION"}: "LIVED",
	}
	for _, p := range []string{"./internal/report", "internal/report/"} {
		for name, file := range map[string]string{"gremlins-style": gremlins, "gokaiju-style": gokaiju} {
			set, err := loadSet(file, p)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(set.Status, want) {
				t.Errorf("%s report with pkg %q: keys %v, want %v", name, p, set.Status, want)
			}
		}
	}
}

func TestLoadSetRootPackageKeepsNames(t *testing.T) {
	dir := t.TempDir()
	gremlins := write(t, dir, "gremlins.json", gremlinsPkgJSON)
	gokaiju := write(t, dir, "gokaiju.json", gokaijuPkgJSON)
	for file, want := range map[string]string{gremlins: "report.go", gokaiju: "internal/report/report.go"} {
		set, err := loadSet(file, ".")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := set.Status[key{want, 3, 5, "ARITHMETIC_BASE"}]; !ok {
			t.Errorf("%s: root package keys %v, want file %q", file, set.Status, want)
		}
	}
}
