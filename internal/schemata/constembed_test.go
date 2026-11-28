package schemata

// Tests for the embedding of mutants in constant expressions.

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

func TestConstClassification(t *testing.T) {
	p := loadTestdata(t, "constshapes")
	ms := markers(t, p)

	arith := func(from, to, mode string) string { return "ARITHMETIC_BASE " + from + ">" + to + " " + mode }
	neg := func(mode string) string { return "INVERT_NEGATIVES ->+ " + mode }
	gt := []string{"CONDITIONALS_BOUNDARY >>>= E", "CONDITIONALS_NEGATION >><= E"}
	lt := []string{"CONDITIONALS_BOUNDARY <><= E", "CONDITIONALS_NEGATION <>>= E"}

	tests := []struct {
		marker string
		want   []string // in source order
	}{
		{"varfloat", []string{arith("+", "-", "E")}},
		{"duration", []string{arith("*", "/", "E")}},
		{"constdecl", []string{arith("*", "/", "F")}},
		{"ret", []string{neg("E")}},
		{"named", []string{arith("*", "/", "E")}},
		{"round", []string{arith("/", "*", "E")}},
		{"arg", []string{arith("+", "-", "E")}},
		{"elems", []string{arith("+", "-", "E"), arith("*", "/", "E")}},
		{"keyed", []string{arith("+", "-", "E")}},
		{"field", []string{arith("*", "/", "E"), arith("-", "+", "E")}},
		{"overflow", []string{arith("-", "+", "F")}},
		{"opassign", []string{arith("*", "/", "E")}},
		{"cmp", append(append([]string{}, gt...), arith("*", "/", "E"))},
		{"mix", []string{arith("/", "*", "E"), arith("+", "-", "E")}},
		{"chain", []string{arith("+", "-", "E"), arith("*", "/", "E"), arith("*", "/", "E")}},
		{"narrow", []string{arith("+", "-", "E")}},
		{"truth", lt},
		{"sleepy", []string{arith("*", "/", "E")}},
		{"twice", []string{arith("*", "/", "E"), arith("+", "-", "E"), arith("*", "/", "E")}},
		{"generic", []string{arith("+", "-", "E"), arith("*", "/", "F")}},
		{"iface", []string{arith("+", "-", "F")}},
		{"spr", []string{arith("+", "-", "F")}},
		{"shifted", []string{arith("+", "-", "F")}},
		{"arr", []string{arith("*", "/", "F")}},
		{"case", []string{arith("+", "-", "F")}},
		{"index", []string{arith("+", "-", "F")}},
		{"local", []string{arith("*", "/", "F")}},
		{"plus", []string{arith("*", "/", "E")}},
		{"conv", []string{arith("*", "/", "E")}},
		{"anyeq", []string{"CONDITIONALS_NEGATION ==>!= E", arith("+", "-", "F")}},
		{"inst", []string{arith("+", "-", "F")}},
		{"positional", []string{arith("+", "-", "E")}},
		{"loosefield", []string{arith("+", "-", "E")}},
		{"divisor", []string{arith("/", "*", "E"), arith("+", "-", "F")}},
		{"modulus", []string{arith("%", "*", "E"), arith("*", "/", "F")}},
	}
	for _, tt := range tests {
		line, ok := ms[tt.marker]
		if !ok {
			t.Fatalf("no marker %q in testdata", tt.marker)
		}
		var got []string
		for _, m := range mutantsOnLine(p, line) {
			got = append(got, describe(m))
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s (line %d):\n got  %q\n want %q", tt.marker, line, got, tt.want)
		}
	}
}

// Embedded constant expressions behave as the original and, with a mutant
// active, as the one-mutant build: the compiler evaluates both expressions, so
// rounding (7/2), untyped float arithmetic (1/2 + 0.5), float32 and typed
// constants come out as the real mutants'.
func TestConstEmbeddingMatchesOriginalAndSingle(t *testing.T) {
	verifyPlan(t, loadTestdata(t, "constshapes"), verification{
		// divisor and modulus: the mutated constant divisor is zero.
		notViable: []string{"overflow", "divisor", "modulus"},
		// 1 <= 2 is true like 1 < 2.
		equivalent: func(m *mutant.Mutant) bool { return m.Type == mutant.ConditionalsBoundary },
	})
}

// Embedded constant mutants record their reach under their own ID and need no
// probe; the mutants that stay Fallback inside functions get one.
func TestConstEmbeddedMutantsHaveNoProbe(t *testing.T) {
	p := loadTestdata(t, "constshapes")
	ms := markers(t, p)
	if _, err := p.Schemata(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ret", "round", "elems", "chain"} {
		for _, m := range mutantsOnLine(p, ms[name]) {
			if m.Mode != mutant.Embedded || m.Probe != 0 {
				t.Errorf("%s: %s has Probe %d", name, describe(m), m.Probe)
			}
		}
	}
	for _, name := range []string{"overflow", "iface", "case", "local"} {
		for _, m := range mutantsOnLine(p, ms[name]) {
			if m.Mode == mutant.Fallback && m.Probe == 0 {
				t.Errorf("%s: fallback mutant in a function has no probe", name)
			}
		}
	}
}

// One constant expression is one call, and a compile error inside it is
// located to all of its mutants, so that the caller can move them to Fallback.
func TestConstGroupIsOneCallAndCanBeLocated(t *testing.T) {
	p := loadTestdata(t, "constshapes")
	ms := markers(t, p)
	line := ms["chain"]
	here := mutantsOnLine(p, line) // + (not constant), then the two * of 60*60*24
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Split(string(overlay[p.Pkg.files[0].path]), "\n")[line-1]
	if got := strings.Count(text, "gokaijuConst["); got != 2 {
		t.Fatalf("want one call level per mutant (2), got %d: %s", got, text)
	}
	if !strings.Contains(text, "60*60*24") || !strings.Contains(text, "60/60*24") || !strings.Contains(text, "60*60/24") {
		t.Errorf("the original and both mutated expressions should appear: %s", text)
	}
	col := strings.Index(text, "gokaijuConst[") + 1
	got := p.Locate(p.Pkg.files[0].path, line, col)
	if len(got) != 3 || got[0] != here[1] || got[1] != here[2] || got[2] != here[0] {
		t.Fatalf("Locate = %v, want the two constant mutants by ID", describeAll(got))
	}

	here[1].Mode = mutant.Fallback
	overlay, err = p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	text = strings.Split(string(overlay[p.Pkg.files[0].path]), "\n")[line-1]
	if got := strings.Count(text, "gokaijuConst["); got != 1 || strings.Contains(text, "60/60*24") {
		t.Errorf("after moving one mutant the chain should keep only the other: %s", text)
	}
	bin := filepath.Join(t.TempDir(), "x.test")
	if out, err := goTestC(p.Pkg.Dir, overlay, bin, p.CompilerFlags()...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A mutant that cannot be embedded because the type is not writable in the
// file, or the context needs a constant, stays one-by-one; the choice is made
// without building. Names a file does not import cannot be used.
func TestConstTypeMustBeWritableInTheFile(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"a.go": "package p\n\nimport \"time\"\n\nvar D = 3 * time.Second\n\nconst Tick = time.Second\n\nfunc Get() time.Duration { return D }\n",
		"b.go": "package p\n\nfunc Same() int {\n\treturn 4 * 5\n}\n\nfunc Other() any { return 4 * 5 }\n\nvar Doubled = Tick * 2\n",
		"c.go": "package p\n\nimport t \"time\"\n\nfunc Alias() t.Duration { return 2 * t.Second }\n\nfunc Shadow() t.Duration {\n\ttime := 5\n\t_ = time\n\treturn 2 * t.Second\n}\n",
	})
	p := loadOne(t, dir)
	modes := map[string]mutant.Mode{}
	for _, m := range p.Mutants {
		modes[filepath.Base(m.File)+":"+strconv.Itoa(m.Line)] = m.Mode
	}
	want := map[string]mutant.Mode{
		"a.go:5":  mutant.Embedded, // var D = 3 * time.Second
		"b.go:4":  mutant.Embedded, // return 4 * 5 in a function returning int
		"b.go:7":  mutant.Fallback, // returned as any
		"c.go:5":  mutant.Embedded, // the file imports time as t
		"c.go:10": mutant.Embedded, // a local variable named time does not matter for t.Duration
		"b.go:9":  mutant.Fallback, // time.Duration cannot be written in b.go, which does not import time
	}
	if !reflect.DeepEqual(modes, want) {
		t.Errorf("modes = %v, want %v", modes, want)
	}
}
