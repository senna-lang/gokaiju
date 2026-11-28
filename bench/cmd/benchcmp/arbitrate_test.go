package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func set(entries map[key]string) mutantSet { return mutantSet{Status: entries} }

func TestCandidates(t *testing.T) {
	a := key{"a.go", 1, 1, "X"} // gokaiju differs from both tools
	b := key{"a.go", 2, 1, "X"} // differs from one tool only
	c := key{"a.go", 3, 1, "X"} // agreement
	d := key{"a.go", 4, 1, "X"} // other tool has no verdict
	e := key{"a.go", 5, 1, "X"} // gokaiju has no verdict
	ref := set(map[key]string{a: "LIVED", b: "KILLED", c: "KILLED", d: "LIVED", e: "NOT COVERED"})
	gr := namedSet{"gremlins", set(map[key]string{a: "KILLED", b: "KILLED", c: "KILLED", d: "TIMED OUT", e: "KILLED"})}
	gm := namedSet{"gomutants", set(map[key]string{a: "KILLED", b: "LIVED", c: "KILLED", d: "LIVED", e: "LIVED"})}
	got := candidates(ref, []namedSet{gr, gm})
	want := []Candidate{
		{a, "LIVED", map[string]string{"gremlins": "KILLED", "gomutants": "KILLED"}},
		{b, "KILLED", map[string]string{"gremlins": "KILLED", "gomutants": "LIVED"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("candidates = %+v, want %+v", got, want)
	}
}

func TestDecide(t *testing.T) {
	P, F, B := outcomePass, outcomeFail, outcomeBuild
	for _, tc := range []struct {
		runs []Outcome
		want string
	}{
		{[]Outcome{F, F, F}, "KILLED"},
		{[]Outcome{P, P, P}, "LIVED"},
		{[]Outcome{F, P, F}, unstable},
		{[]Outcome{P, P, F}, unstable},
		{[]Outcome{B}, notViable},
		{[]Outcome{B, B, B}, notViable},
		{[]Outcome{F, B, F}, unstable},
		{[]Outcome{outcomeTimeout}, timedOut},
		{[]Outcome{outcomeTimeout, F}, unstable},
		{nil, unstable},
	} {
		if got := decide(tc.runs); got != tc.want {
			t.Errorf("decide(%v) = %q, want %q", tc.runs, got, tc.want)
		}
	}
}

func TestSummarize(t *testing.T) {
	k := func(line int) key { return key{"a.go", line, 1, "X"} }
	arbs := []Arbitration{
		// gokaiju right, both tools wrong
		{Candidate: Candidate{k(1), "LIVED", map[string]string{"gremlins": "KILLED", "gomutants": "KILLED"}}, Verdict: "LIVED"},
		// gokaiju wrong; gremlins agrees with the verdict, gomutants is wrong too
		{Candidate: Candidate{k(2), "LIVED", map[string]string{"gremlins": "KILLED", "gomutants": "LIVED"}}, Verdict: "KILLED"},
		// unstable: not counted anywhere but arbitrated and unstable
		{Candidate: Candidate{k(3), "LIVED", map[string]string{"gremlins": "KILLED"}}, Verdict: unstable},
		// gokaiju gave KILLED, the mutant does not compile: gokaiju and the tool are both off
		{Candidate: Candidate{k(4), "KILLED", map[string]string{"gomutants": "LIVED"}}, Verdict: notViable},
	}
	got := summarize(arbs)
	if got.Arbitrated != 4 || got.Unstable != 1 || got.Mismatches != 2 {
		t.Errorf("summary = %+v, want arbitrated 4, unstable 1, mismatches 2", got)
	}
	if got.OtherWrong["gremlins"] != 1 || got.OtherWrong["gomutants"] != 3 || got.OtherWrongTotal() != 4 {
		t.Errorf("OtherWrong = %v, want gremlins 1, gomutants 3", got.OtherWrong)
	}
}

const sample = `package a

func f(x, y int) int {
	if x < y && x != -y {
		x++
	}
	z := x - y
	return z * 2 % 3 / -x
}
`

func TestMutate(t *testing.T) {
	// Columns are 1-based bytes; the file uses tabs.
	for _, tc := range []struct {
		name      string
		line, col int
		typ       string
		old, new  string // the changed source line, before and after
	}{
		{"boundary", 4, 7, "CONDITIONALS_BOUNDARY", "if x < y", "if x <= y"},
		{"negation lt", 4, 7, "CONDITIONALS_NEGATION", "if x < y", "if x >= y"},
		{"negation ne", 4, 16, "CONDITIONALS_NEGATION", "x != -y", "x == -y"},
		{"unary minus", 4, 19, "INVERT_NEGATIVES", "!= -y", "!= +y"},
		{"incdec", 5, 4, "INCREMENT_DECREMENT", "x++", "x--"},
		{"binary minus", 7, 9, "ARITHMETIC_BASE", "x - y", "x + y"},
		{"mul", 8, 11, "ARITHMETIC_BASE", "z * 2", "z / 2"},
		{"rem", 8, 15, "ARITHMETIC_BASE", "2 % 3", "2 * 3"},
		{"div", 8, 19, "ARITHMETIC_BASE", "3 / -x", "3 * -x"},
	} {
		got, err := mutate("a.go", []byte(sample), tc.line, tc.col, tc.typ)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		oldLines := strings.Split(sample, "\n")
		newLines := strings.Split(string(got), "\n")
		if len(oldLines) != len(newLines) {
			t.Errorf("%s: line count changed", tc.name)
			continue
		}
		var changed []int
		for i := range oldLines {
			if oldLines[i] != newLines[i] {
				changed = append(changed, i)
			}
		}
		if len(changed) != 1 || changed[0] != tc.line-1 {
			t.Errorf("%s: changed lines %v, want only line %d", tc.name, changed, tc.line)
			continue
		}
		if !strings.Contains(oldLines[tc.line-1], tc.old) || !strings.Contains(newLines[tc.line-1], tc.new) {
			t.Errorf("%s: line %q became %q, want %q -> %q", tc.name, oldLines[tc.line-1], newLines[tc.line-1], tc.old, tc.new)
		}
	}
}

func TestMutateErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		line, col int
		typ       string
	}{
		{"no operator there", 4, 8, "CONDITIONALS_NEGATION"},
		{"binary minus is not INVERT_NEGATIVES", 7, 9, "INVERT_NEGATIVES"},
		{"unary minus is not ARITHMETIC_BASE", 4, 19, "ARITHMETIC_BASE"},
		{"no replacement for && in this type", 4, 11, "ARITHMETIC_BASE"},
		{"= has no replacement", 7, 4, "CONDITIONALS_NEGATION"},
		{"unknown type", 4, 7, "NOPE"},
		{"line outside the file", 99, 1, "ARITHMETIC_BASE"},
	} {
		if _, err := mutate("a.go", []byte(sample), tc.line, tc.col, tc.typ); err == nil {
			t.Errorf("%s: no error", tc.name)
		}
	}
}

func TestArbitrateOverlay(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "a.go")
	if err := os.WriteFile(srcPath, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Candidate{Key: key{"a.go", 4, 7, "CONDITIONALS_BOUNDARY"}, Reference: "LIVED", Others: map[string]string{"gremlins": "KILLED"}}
	var runsSeen int
	run := func(d, pkg, overlay string) (Outcome, error) {
		runsSeen++
		// The overlay maps the real file to a copy with the mutation.
		if got := mutatedSource(t, overlay); !strings.Contains(got, "if x <= y") {
			t.Errorf("overlay target = %q, want the mutated source", got)
		}
		return outcomePass, nil
	}
	a, err := arbitrate(c, dir, ".", run, arbitrationRuns)
	if err != nil {
		t.Fatal(err)
	}
	if a.Verdict != "LIVED" || len(a.Runs) != 3 || runsSeen != 3 {
		t.Errorf("arbitration = %+v with %d runs", a, runsSeen)
	}
	if got, _ := os.ReadFile(srcPath); string(got) != sample {
		t.Error("the source file was modified")
	}

	// A compile error stops after one run.
	n := 0
	a, err = arbitrate(c, dir, ".", func(string, string, string) (Outcome, error) { n++; return outcomeBuild, nil }, arbitrationRuns)
	if err != nil || a.Verdict != notViable || n != 1 {
		t.Errorf("build failure: %+v, %v, %d runs", a, err, n)
	}

	// A mutation that cannot be applied is an error, not a skip.
	bad := Candidate{Key: key{"a.go", 4, 8, "CONDITIONALS_BOUNDARY"}}
	if _, err := arbitrate(bad, dir, ".", run, arbitrationRuns); err == nil {
		t.Error("expected an error for a position without an operator")
	}
}

func TestMutateKeepsTokensApart(t *testing.T) {
	for _, tc := range []struct {
		expr string
		op   int // index of the operator in expr
		typ  string
		want string
	}{
		{"a +-b", 2, "ARITHMETIC_BASE", "a - -b"},
		{"a+-b", 1, "ARITHMETIC_BASE", "a- -b"},
		{"a -+b", 2, "ARITHMETIC_BASE", "a + +b"},
		{"a - -b", 2, "ARITHMETIC_BASE", "a + -b"},
		{"a - -b", 4, "INVERT_NEGATIVES", "a - +b"},
		{"a+-b", 2, "INVERT_NEGATIVES", "a+ +b"},
		{"a + -b", 4, "INVERT_NEGATIVES", "a + +b"},
		{"x**p", 1, "ARITHMETIC_BASE", "x/ *p"},
		{"x* *p", 1, "ARITHMETIC_BASE", "x/ *p"},
		{"a /b", 2, "ARITHMETIC_BASE", "a *b"},
		{"a < -b", 2, "CONDITIONALS_BOUNDARY", "a <= -b"},
	} {
		src := "package a\n\nvar _ = " + tc.expr + "\n"
		col := len("var _ = ") + tc.op + 1
		got, err := mutate("a.go", []byte(src), 3, col, tc.typ)
		if err != nil {
			t.Errorf("%q: %v", tc.expr, err)
			continue
		}
		want := "package a\n\nvar _ = " + tc.want + "\n"
		if string(got) != want {
			t.Errorf("%q: got %q, want %q", tc.expr, got, want)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "a.go", got, 0); err != nil {
			t.Errorf("%q: the mutated source does not parse: %v", tc.expr, err)
		}
	}
}
