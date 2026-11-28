package schemata

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

func TestAnalyzeClassification(t *testing.T) {
	p := loadShapes(t)
	ms := markers(t, p)

	arith := func(from, to, mode string) string { return "ARITHMETIC_BASE " + from + ">" + to + " " + mode }
	boundary := func(from, to string) string { return "CONDITIONALS_BOUNDARY " + from + ">" + to + " E" }
	negation := func(from, to string) string { return "CONDITIONALS_NEGATION " + from + ">" + to + " E" }
	incdec := func(from, to, mode string) string { return "INCREMENT_DECREMENT " + from + ">" + to + " " + mode }
	lt := []string{boundary("<", "<="), negation("<", ">=")}

	tests := []struct {
		marker string
		want   []string // in source order
	}{
		{"init", []string{arith("+", "-", "E")}},
		{"constdecl", []string{arith("+", "-", "F")}},
		{"constcat", []string{arith("+", "-", "R")}},
		{"usek", []string{arith("*", "/", "E")}}, // K*2 is a constant expression, embedded as a return value
		{"untyped", []string{arith("+", "-", "E")}},
		{"untypedfloat", []string{arith("*", "/", "E")}},
		{"named", []string{arith("-", "+", "E")}},
		{"generic", []string{arith("*", "/", "E"), arith("+", "-", "E")}},
		{"mixed", []string{arith("+", "-", "E")}}, // only the compiler can tell
		{"nan", lt},
		{"nilcmp", []string{negation("==", "!=")}},
		{"iface", []string{negation("!=", "==")}},
		{"loop", append(append([]string{}, lt...), incdec("++", "--", "E"))},
		{"loopsum", []string{arith("+", "-", "E")}},
		{"labeledif", []string{boundary(">", ">="), negation(">", "<=")}},
		{"labeledinc", []string{incdec("++", "--", "E")}},
		{"sameline", []string{arith("+", "-", "E"), arith("-", "+", "E"), arith("*", "/", "E")}},
		{"nested", []string{arith("+", "-", "E"), arith("*", "/", "E")}},
		{"eval", []string{arith("+", "-", "E"), arith("*", "/", "E"), arith("-", "+", "E")}},
		{"multiline", []string{arith("+", "-", "E")}},
		{"constlocal", []string{arith("*", "/", "F")}},
		{"mulzero", []string{arith("*", "/", "F")}}, // x/0 must be judged by the compiler
		{"mapinc", []string{incdec("++", "--", "F")}},
		{"cat", []string{arith("+", "-", "R")}},
		{"strless", lt},
		{"negate", []string{"INVERT_NEGATIVES ->+ E"}},
		{"constneg", []string{"INVERT_NEGATIVES ->+ E"}}, // see constembed_test.go for the rules
		{"small", []string{arith("-", "+", "E")}},
		{"mod", []string{arith("%", "*", "E")}},
		{"div", []string{arith("/", "*", "E")}},
		{"typedbool", lt},
		{"shift", []string{arith("+", "-", "E")}},
		{"dec", []string{incdec("--", "++", "E")}},
		{"pointer", []string{incdec("++", "--", "E")}},
		{"slice", []string{arith("+", "-", "E"), incdec("++", "--", "E")}},
		{"closure", []string{arith("*", "/", "E")}},
		{"pkgfunc", []string{arith("-", "+", "E")}},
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

func TestAnalyzeRejectedIsNotViable(t *testing.T) {
	p := loadShapes(t)
	for _, m := range p.Mutants {
		if (m.Mode == mutant.Rejected) != (m.Status == mutant.NotViable) {
			t.Errorf("mutant %d (%s): Mode %v with Status %q", m.ID, describe(m), m.Mode, m.Status)
		}
	}
}

// Loop conditions, increments and arithmetic on one line each get distinct
// positions: the column of the operator token, in bytes.
func TestAnalyzePositionsAreOperatorTokens(t *testing.T) {
	p := loadShapes(t)
	line := markers(t, p)["sameline"]
	text := strings.Split(string(p.Pkg.files[0].src), "\n")[line-1]
	var cols []int
	for _, m := range mutantsOnLine(p, line) {
		cols = append(cols, m.Column)
		if text[m.Column-1:m.Column] != m.Original {
			t.Errorf("column %d holds %q, mutant says %q", m.Column, text[m.Column-1:m.Column], m.Original)
		}
	}
	want := []int{strings.Index(text, "+") + 1, strings.Index(text, "- ") + 1, strings.Index(text, "*") + 1}
	if !reflect.DeepEqual(cols, want) {
		t.Errorf("columns = %v, want %v", cols, want)
	}

	loop := markers(t, p)["loop"]
	text = strings.Split(string(p.Pkg.files[0].src), "\n")[loop-1]
	for _, m := range mutantsOnLine(p, loop) {
		if got := text[m.Column-1 : m.Column-1+len(m.Original)]; got != m.Original {
			t.Errorf("loop column %d holds %q, mutant says %q", m.Column, got, m.Original)
		}
	}
}

func TestAnalyzeIDsAreOneBasedAndInSourceOrder(t *testing.T) {
	p := loadShapes(t)
	if len(p.Mutants) == 0 {
		t.Fatal("no mutants")
	}
	typeOrder := func(a, b *mutant.Mutant) bool { return a.Type < b.Type }
	for i, m := range p.Mutants {
		if m.ID != i+1 {
			t.Fatalf("mutants[%d].ID = %d", i, m.ID)
		}
		if i == 0 {
			continue
		}
		prev := p.Mutants[i-1]
		inOrder := prev.Line < m.Line ||
			prev.Line == m.Line && prev.Column < m.Column ||
			prev.Line == m.Line && prev.Column == m.Column && typeOrder(prev, m)
		if !inOrder {
			t.Errorf("mutant %d (%d:%d %s) before %d (%d:%d %s)", prev.ID, prev.Line, prev.Column, prev.Type, m.ID, m.Line, m.Column, m.Type)
		}
	}
	// Re-analysing gives the same numbering.
	q := loadShapes(t)
	for i := range p.Mutants {
		if describe(p.Mutants[i]) != describe(q.Mutants[i]) || p.Mutants[i].Line != q.Mutants[i].Line {
			t.Fatalf("mutant %d differs between runs", i+1)
		}
	}
}

func TestIDsFollowFileNameThenOffset(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"b.go": "package p\n\nfunc B(x int) int { return x + 1 }\n",
		"a.go": "package p\n\nfunc A(x int) int { return x - 1 }\n\nfunc A2(x int) int { return x * 2 }\n",
	})
	p := loadOne(t, dir)
	var got []string
	for _, m := range p.Mutants {
		got = append(got, strings.TrimPrefix(m.File, p.Pkg.Dir+"/")+":"+m.Original)
	}
	want := []string{"a.go:-", "a.go:*", "b.go:+"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	for i, m := range p.Mutants {
		if m.ID != i+1 {
			t.Errorf("ID %d at index %d", m.ID, i)
		}
	}
}

func TestLoadResolvesPathsAndModule(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{"p.go": "package p\n\nfunc F(x int) int { return x + 1 }\n"})
	p := loadOne(t, dir)
	real, err := resolveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Pkg.Dir != real || p.Pkg.ModuleDir != real {
		t.Errorf("Dir %q ModuleDir %q, want %q", p.Pkg.Dir, p.Pkg.ModuleDir, real)
	}
	if p.Pkg.Module != "example.com/tmpmod" || p.Pkg.ImportPath != "example.com/tmpmod" {
		t.Errorf("Module %q ImportPath %q", p.Pkg.Module, p.Pkg.ImportPath)
	}
	if len(p.Mutants) != 1 || p.Mutants[0].File != real+"/p.go" {
		t.Errorf("mutants = %+v", p.Mutants)
	}
}

func TestLoadSkipsTestFiles(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go":      "package p\n\nfunc F(x int) int { return x + 1 }\n",
		"p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { _ = 1 + F(2) }\n",
	})
	if n := len(loadOne(t, dir).Mutants); n != 1 {
		t.Errorf("got %d mutants, want only the one in p.go", n)
	}
}

func TestLoadReportsPackageThatDoesNotCompile(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{"p.go": "package p\n\nfunc F() int { return undefined }\n"})
	if _, err := Load(dir, []string{"."}); err == nil {
		t.Fatal("want an error for a package that does not type-check")
	}
}

func TestCgoFilesAreNotMutated(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	if out, _ := exec.Command("go", "env", "CGO_ENABLED").Output(); strings.TrimSpace(string(out)) != "1" {
		t.Skip("cgo disabled")
	}
	dir := writeModule(t, "1.25", map[string]string{
		"c.go": "package p\n\n// static int twice(int x) { return x * 2; }\nimport \"C\"\n\nfunc Twice(x int) int { return int(C.twice(C.int(x))) + 0 }\n",
		"p.go": "package p\n\nfunc F(x int) int { return x + 1 }\n",
	})
	p := loadOne(t, dir)
	if len(p.Mutants) != 1 || !strings.HasSuffix(p.Mutants[0].File, "p.go") {
		t.Errorf("mutants = %+v, want only the one in p.go", p.Mutants)
	}
}
