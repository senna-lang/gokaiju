package schemata

// Regression tests for shapes of target packages that embedding must survive:
// names that collide with the helper's imports, package-variable
// initialisation order, probe placement, probes next to embedded units, and
// symlinked source files.

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// The helper file's imports must not collide with identifiers the target
// package declares at package level, in source or test files.
func TestSchemataSurvivesNamesThatCollideWithHelperImports(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go": `package p

type atomic int

var os = 3

func cmp(a, b int) int { return a - b }

func sync() int { return 4 }

func Calc(a, b int) int {
	if a < b {
		return cmp(a, b) + os + sync()
	}
	return a * b
}
`,
		"p_test.go": `package p

import (
	"fmt"
	"testing"
)

func strconv() int { return 5 }

func TestDump(t *testing.T) { fmt.Println(Calc(1, 2), Calc(3, 2), atomic(1), strconv()) }
`,
	})
	p := loadOne(t, dir)
	bin := filepath.Join(t.TempDir(), "collide.test")
	if moved := buildSchemata(t, p, bin); len(moved) != 0 {
		t.Fatalf("moved %v", describeAll(moved))
	}
	if got := strings.TrimSpace(dump(t, bin, p.Pkg.Dir)); !strings.HasPrefix(got, "6 6 1 5") {
		t.Errorf("baseline output %q, want \"6 6 1 5\" first", got)
	}
	changed := 0
	base := dump(t, bin, p.Pkg.Dir)
	for _, m := range p.Mutants {
		if dump(t, bin, p.Pkg.Dir, "GOKAIJU_MUTANT="+strconv.Itoa(m.ID)) != base {
			changed++
		}
	}
	if changed == 0 {
		t.Error("no mutant changed the output")
	}
}

// Embedding must not reorder the initialisation of package variables: the
// helper may not make "var a" wait for state that "var b" does not need.
func TestSchemataKeepsInitializationOrder(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{"p.go": initOrderSource, "p_test.go": initOrderTest})
	p := loadOne(t, dir)
	tmp := t.TempDir()

	plain := filepath.Join(tmp, "plain.test")
	if out, err := goTestC(dir, nil, plain); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := dump(t, plain, p.Pkg.Dir)
	if !strings.HasPrefix(want, "a,b,c\n") {
		t.Fatalf("original initialisation order is %q", want)
	}
	bin := filepath.Join(tmp, "schemata.test")
	buildSchemata(t, p, bin)
	if got := dump(t, bin, p.Pkg.Dir); got != want {
		t.Errorf("initialisation order changed: %q, want %q", got, want)
	}
	if got := dump(t, bin, p.Pkg.Dir, "GOKAIJU_COVER="+filepath.Join(tmp, "cover")); got != want {
		t.Errorf("initialisation order changed with cover on: %q, want %q", got, want)
	}
}

const probeSource = `package p

// tbl is indexed with constants below: an index must be a constant expression
// here, so its mutants stay Fallback and get probes.
var tbl = []int{10, 20, 30, 40}

func Branch(x int) int {
	if x > 100 {
		return tbl[1+2] // M:branch
	}
	return x
}

func IfCond(x int) int {
	if x > 0 {
		return x
	}
	if x < tbl[1+1] { // M:ifcond
		return 1
	}
	return 0
}

func ForHeader(n int) int {
	if n < 0 {
		return 0
	}
	s := 0
	for i := 0; i < tbl[1+1]; i++ { // M:forheader
		s = s + i
	}
	return s
}

func SwitchCase(x int) int {
	if x < 0 {
		return 0
	}
	switch x {
	case 1 + 1: // M:switchcase
		return 2
	}
	return x
}

func ElseIf(x int) int {
	if x < 0 {
		return 0
	}
	if x == 1 {
		return 1
	} else if x == tbl[0+1] { // M:elseif
		return 2
	}
	return x
}

func ElseInit(x int) int {
	if x < 0 {
		return 0
	}
	if x == 1 {
		return 1
	} else if y := x * 2; y > tbl[1+1] { // M:elseinit
		return y
	}
	return x
}

func Labeled(n int) int {
	if n < 0 {
		return 0
	}
	c := 0
outer:
	for i := 0; i < tbl[1+1]; i++ { // M:labeled
		for j := 0; j < 2; j++ {
			c = c + j
			if c > 50 {
				continue outer
			}
		}
	}
	return c
}

func Lit(n int) int {
	g := func(x int) int { return x * 0 } // M:lit
	if n > 0 {
		return g(n)
	}
	return 0
}

func TwoStatements(n int) int {
	a := tbl[1+1] // M:two1
	if n > 0 {
		return a
	}
	b := tbl[2+1] // M:two2
	return b
}
`

const probeTest = `package p

import (
	"os"
	"testing"
)

func TestCall(t *testing.T) {
	calls := map[string]func(){
		"Branch5":     func() { Branch(5) },
		"Branch500":   func() { Branch(500) },
		"IfCond5":     func() { IfCond(5) },
		"IfCond-1":    func() { IfCond(-1) },
		"ForHeader-1": func() { ForHeader(-1) },
		"ForHeader3":  func() { ForHeader(3) },
		"SwitchCase-1": func() { SwitchCase(-1) },
		"SwitchCase1": func() { SwitchCase(1) },
		"ElseIf-1":    func() { ElseIf(-1) },
		"ElseIf1":     func() { ElseIf(1) },
		"ElseIf2":     func() { ElseIf(2) },
		"ElseInit-1":  func() { ElseInit(-1) },
		"ElseInit1":   func() { ElseInit(1) },
		"Labeled3":    func() { Labeled(3) },
		"Lit0":        func() { Lit(0) },
		"Lit1":        func() { Lit(1) },
		"Two1":        func() { TwoStatements(1) },
		"Two0":        func() { TwoStatements(0) },
	}
	calls[os.Getenv("CALL")]()
}
`

// A probe sits just before the statement that holds the Fallback mutant, so it
// is reached exactly when that statement is.
func TestProbeIsBeforeTheStatementWithTheMutant(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{"p.go": probeSource, "p_test.go": probeTest})
	p := loadOne(t, dir)

	bin := filepath.Join(t.TempDir(), "probe.test")
	if moved := buildSchemata(t, p, bin); len(moved) != 0 {
		t.Fatalf("moved %v", describeAll(moved))
	}

	tests := []struct {
		call, marker string
		reached      bool
	}{
		{"Branch5", "branch", false},
		{"Branch500", "branch", true},
		{"IfCond5", "ifcond", false},
		{"IfCond-1", "ifcond", true},
		{"ForHeader-1", "forheader", false},
		{"ForHeader3", "forheader", true},
		{"SwitchCase-1", "switchcase", false},
		{"SwitchCase1", "switchcase", true},
		{"ElseIf-1", "elseif", false},
		{"ElseIf1", "elseif", false}, // the chain is reached, the else-if condition is not
		{"ElseIf2", "elseif", true},
		{"ElseInit-1", "elseinit", false},
		{"ElseInit1", "elseinit", true}, // an else-if with an init statement stays with the chain
		{"Lit0", "lit", false},          // the literal is defined but never called
		{"Lit1", "lit", true},
		{"Two1", "two1", true},
		{"Two1", "two2", false},
		{"Two0", "two2", true},
	}
	for _, tt := range tests {
		probe := fallbackProbe(t, p, tt.marker)
		lines := coverLines(t, bin, p.Pkg.Dir, tt.call)
		if got := hasProbe(lines, probe); got != tt.reached {
			t.Errorf("%s: probe of %s (p%d) reached = %v, want %v (cover %v)", tt.call, tt.marker, probe, got, tt.reached, lines)
		}
	}

	// The header of a labeled loop cannot get a probe: break and continue need
	// the label on the loop itself, and a probe before the label is skipped by
	// goto. Its mutants count as always reached.
	if got := fallbackProbe(t, p, "labeled"); got != 0 {
		t.Errorf("constant in a labeled loop header: Probe = %d, want 0", got)
	}
	if fallbackProbe(t, p, "two1") == fallbackProbe(t, p, "two2") {
		t.Error("two statements of one function share a probe")
	}
}

// The probe and an embedded unit may start at the same offset, and an
// unformatted body puts the probe right after "{".
func TestProbeNextToEmbeddedUnit(t *testing.T) {
	src := "package p\n\n" +
		"func F(a []int) {a[2*3]++}\n\n" + // statement is the ++ unit and holds a constant
		"func G(n int) int {n++; _ = 2 * 3; return n}\n\n" +
		"func H(n int) int {return 2*3 + n}\n"
	dir := writeModule(t, "1.25", map[string]string{
		"p.go": src,
		"p_test.go": `package p

import (
	"fmt"
	"testing"
)

func TestDump(t *testing.T) {
	a := make([]int, 10)
	F(a)
	fmt.Println(a[6], G(1), H(1))
}
`,
	})
	p := loadOne(t, dir)
	bin := filepath.Join(t.TempDir(), "next.test")
	if moved := buildSchemata(t, p, bin); len(moved) != 0 {
		t.Fatalf("moved %v", describeAll(moved))
	}
	if got := strings.TrimSpace(dump(t, bin, p.Pkg.Dir)); !strings.HasPrefix(got, "1 2 7") {
		t.Errorf("output %q, want \"1 2 7\" first", got)
	}
	for _, m := range p.Mutants {
		if m.Mode == mutant.Fallback && m.Probe == 0 {
			t.Errorf("mutant %d (%s) in a function has no probe", m.ID, describe(m))
		}
	}
}

// Source files that are symbolic links must be mutated through the path the go
// tool opens (inside the package directory), not the link target.
func TestSchemataAndSingleWorkOnSymlinkedSourceFiles(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"shared/foo.go": "package p\n\nfunc Foo(a, b int) int { return a + b }\n",
		"pkg/p_test.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDump(t *testing.T) { fmt.Println(Foo(5, 3)) }\n",
	})
	pkgDir := filepath.Join(dir, "pkg")
	if err := os.Symlink("../shared/foo.go", filepath.Join(pkgDir, "foo.go")); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	pkgs, err := Load(pkgDir, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Analyze(pkgs[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Mutants) != 1 {
		t.Fatalf("got %d mutants", len(plan.Mutants))
	}
	m := plan.Mutants[0]
	if filepath.Dir(m.File) != plan.Pkg.Dir {
		t.Fatalf("mutant file %s is not inside the package directory %s", m.File, plan.Pkg.Dir)
	}

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "sym.test")
	buildSchemata(t, plan, bin)
	if got := firstLine(dump(t, bin, plan.Pkg.Dir)); got != "8" {
		t.Fatalf("baseline %q", got)
	}
	if got := firstLine(dump(t, bin, plan.Pkg.Dir, "GOKAIJU_MUTANT=1")); got != "2" {
		t.Errorf("embedded mutant did not take effect through the symlink: output %q, want 2", got)
	}

	overlay, err := plan.Single(m)
	if err != nil {
		t.Fatal(err)
	}
	single := filepath.Join(tmp, "single.test")
	if out, err := goTestC(plan.Pkg.Dir, overlay, single); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := firstLine(dump(t, single, plan.Pkg.Dir)); got != "2" {
		t.Errorf("Single did not take effect through the symlink: output %q, want 2", got)
	}
}

// A package that has its own 0_gokaiju_schemata.go keeps it (rewritten like any
// other file) and gets the helper under a different name.
func TestHelperFileDoesNotReplaceAUserFileOfTheSameName(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"0_gokaiju_schemata.go": "package p\n\nfunc A(a int) int { return a + 1 }\n",
		"a.go":                  "package p\n\nfunc C(a int) int { return a * 2 }\n",
	})
	p := loadOne(t, dir)
	helper, err := p.helperPath()
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	user := filepath.Join(p.Pkg.Dir, "0_gokaiju_schemata.go")
	if helper == user || overlay[helper] == nil {
		t.Errorf("helper %s: want a different path in the overlay", helper)
	}
	if !bytes.Contains(overlay[user], []byte("gokaijuAddSub")) {
		t.Error("the user's own 0_gokaiju_schemata.go should still be rewritten")
	}
}
