package schemata

// Tests for the generated helper file: where it sorts, when it reads the
// environment, and why both matter.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// schemataWithin calls Schemata and fails the test if it does not return in
// time (a loop that never ends is a bug this suite has to see, not hang on).
func schemataWithin(t *testing.T, p *Plan) (map[string][]byte, error) {
	t.Helper()
	type result struct {
		overlay map[string][]byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		o, err := p.Schemata()
		done <- result{o, err}
	}()
	select {
	case r := <-done:
		return r.overlay, r.err
	case <-time.After(20 * time.Second):
		t.Fatal("Schemata did not return within 20s")
		return nil, nil
	}
}

// Files the go tool does not compile (leading "." or "_", directories, names
// not ending in .go, broken symlinks) do not influence the helper's name.
func TestHelperPathIgnoresFilesTheGoToolIgnores(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go":       "package p\n\nfunc F(a int) int { return a + 1 }\n",
		"_a.go":      "this is not Go",
		"._a.go":     "this is not Go",
		"x.go.bak":   "this is not Go",
		"d.go/x.txt": "a directory named like a Go file",
	})
	if err := os.Symlink("nothing", filepath.Join(dir, ".#a.go")); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	p := loadOne(t, dir)
	overlay, err := schemataWithin(t, p)
	if err != nil {
		t.Fatal(err)
	}
	if overlay[filepath.Join(p.Pkg.Dir, "0_gokaiju_schemata.go")] == nil {
		t.Errorf("helper not at the default name; keys %v", keys(overlay))
	}
}

// A compiled file whose name sorts before every possible helper name makes it
// impossible to put the helper first: that is an error naming the file, not a
// search that never ends.
func TestHelperPathErrorsWhenNoNameSortsFirst(t *testing.T) {
	for _, bad := range []string{"0.go", "00-x.go"} {
		t.Run(bad, func(t *testing.T) {
			dir := writeModule(t, "1.25", map[string]string{
				"p.go": "package p\n\nfunc F(a int) int { return a + 1 }\n",
				bad:    "package p\n\nfunc G(a int) int { return a - 1 }\n",
			})
			p := loadOne(t, dir)
			_, err := schemataWithin(t, p)
			if err == nil || !strings.Contains(err.Error(), bad) {
				t.Fatalf("err = %v, want an error naming %s", err, bad)
			}
		})
	}
}

// Names that start with zeros are handled by adding more zeros.
func TestHelperPathBeatsNamesWithLeadingZeros(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"0_gokaiju_schemata.go": "package p\n\nfunc A(a int) int { return a + 1 }\n",
		"000_b.go":              "package p\n\nfunc B(a int) int { return a - 1 }\n",
		"0_z.go":                "package p\n\nfunc C(a int) int { return a * 2 }\n",
	})
	p := loadOne(t, dir)
	helper, err := p.helperPath()
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(helper)
	for _, f := range p.Pkg.files {
		if base := filepath.Base(f.path); base <= name {
			t.Errorf("helper %s does not sort before %s", name, base)
		}
	}
}

// The helper reads GOKAIJU_MUTANT / GOKAIJU_COVER in its own init, which runs
// before every other init and before TestMain, so code that clears the
// environment cannot hide the switch.
func TestHelperReadsEnvironmentBeforeUserCode(t *testing.T) {
	variants := map[string]map[string]string{
		"TestMain": {
			"p_test.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Clearenv(); os.Exit(m.Run()) }\n\nfunc TestDump(t *testing.T) { fmt.Println(Add(5, 3)) }\n",
			"p.go":      "package p\n\nfunc Add(a, b int) int { return a + b }\n",
		},
		"init": {
			"p_test.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDump(t *testing.T) { fmt.Println(Add(5, 3)) }\n",
			"p.go":      "package p\n\nimport \"os\"\n\nfunc init() { os.Clearenv() }\n\nfunc Add(a, b int) int { return a + b }\n",
		},
		"init in a file that sorts first among user files": {
			"p_test.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDump(t *testing.T) { fmt.Println(Add(5, 3)) }\n",
			"a.go":      "package p\n\nimport \"os\"\n\nfunc init() { os.Unsetenv(\"GOKAIJU_MUTANT\"); os.Unsetenv(\"GOKAIJU_COVER\") }\n",
			"p.go":      "package p\n\nfunc Add(a, b int) int { return a + b }\n",
		},
	}
	for name, files := range variants {
		t.Run(name, func(t *testing.T) {
			dir := writeModule(t, "1.25", files)
			p := loadOne(t, dir)
			tmp := t.TempDir()
			bin := filepath.Join(tmp, "env.test")
			buildSchemata(t, p, bin)
			cover := filepath.Join(tmp, "cover")
			got := dump(t, bin, p.Pkg.Dir, "GOKAIJU_MUTANT=1", "GOKAIJU_COVER="+cover)
			if firstLine(got) != "2" {
				t.Errorf("mutant did not become active: output %q, want 2 first", got)
			}
			data, err := os.ReadFile(cover)
			if err != nil || !strings.Contains(string(data), "m1") {
				t.Errorf("reach was not recorded: %q (%v)", data, err)
			}
		})
	}
}

// initOrderTest prints the order in which the package variables of
// initOrderSource were initialised.
const initOrderTest = `package p

import (
	"fmt"
	"testing"
)

func TestDump(t *testing.T) { fmt.Println(Reg()) }
`

const initOrderSource = `package p

import (
	"os"
	"strings"
)

var reg []string

func add(n string, v int) int {
	reg = append(reg, n)
	return v
}

var a = add("a", 1+len(os.Args))
var b = add("b", 2)
var c = add("c", b-1)

func Reg() string { return strings.Join(reg, ",") }
`

// Two things keep the initialisation order: the helper's variables have no
// initialisers, and the helper file is declared before every other file. This
// pins the second one: with the helper named to sort last, "a" is initialised
// after "b".
func TestHelperFileNameKeepsInitializationOrder(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go":      initOrderSource,
		"p_test.go": initOrderTest,
	})
	p := loadOne(t, dir)
	tmp := t.TempDir()
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	helper, err := p.helperPath()
	if err != nil {
		t.Fatal(err)
	}

	first := filepath.Join(tmp, "first.test")
	if out, err := goTestC(p.Pkg.Dir, overlay, first, p.CompilerFlags()...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := firstLine(dump(t, first, p.Pkg.Dir)); got != "a,b,c" {
		t.Fatalf("helper first: order %q, want a,b,c", got)
	}

	last := map[string][]byte{}
	for k, v := range overlay {
		last[k] = v
	}
	delete(last, helper)
	last[filepath.Join(p.Pkg.Dir, "zz_gokaiju_schemata.go")] = overlay[helper]
	late := filepath.Join(tmp, "late.test")
	if out, err := goTestC(p.Pkg.Dir, last, late, p.CompilerFlags()...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := firstLine(dump(t, late, p.Pkg.Dir)); got == "a,b,c" {
		t.Errorf("helper last: order is still %q; the file name no longer matters, revisit helperPath", got)
	}
}
