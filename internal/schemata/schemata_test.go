package schemata

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// verification says what verifyPlan expects of a testdata package.
type verification struct {
	// notViable are markers whose Fallback mutants must not compile on their
	// own (Single must fail to build them).
	notViable []string
	// moved is the marker of the only mutants the embedded build may fail on;
	// the build loop must have moved at least one of them to Fallback. Empty:
	// the embedded build must compile as is.
	moved string
	// equivalent reports mutants that legitimately do not change the output.
	equivalent func(m *mutant.Mutant) bool
}

// verifyPlan checks the embedded build against the original and against the
// one-mutant builds: it must behave like the original when no mutant is active,
// like the one-mutant build when mutant k is active, and must change nothing
// else. This builds and runs real test binaries through "go test -c -overlay".
func verifyPlan(t *testing.T, p *Plan, v verification) {
	ms := markers(t, p)
	dir := p.Pkg.Dir
	tmp := t.TempDir()

	plain := filepath.Join(tmp, "plain.test")
	if out, err := goTestC(dir, nil, plain); err != nil {
		t.Fatalf("plain build: %v\n%s", err, out)
	}
	original := dump(t, plain, dir)

	bin := filepath.Join(tmp, "schemata.test")
	moved := buildSchemata(t, p, bin)
	for _, m := range moved {
		if v.moved == "" || m.Line != ms[v.moved] {
			t.Errorf("mutant %d (line %d, %s) was moved to Fallback by a compile error", m.ID, m.Line, describe(m))
		}
	}
	if v.moved != "" && len(moved) == 0 {
		t.Errorf("the %s shape should have failed to compile when embedded", v.moved)
	}

	if got := dump(t, bin, dir); got != original {
		t.Fatalf("no active mutant: output differs from the original build\n--- original\n%s--- embedded\n%s", original, got)
	}
	for _, env := range []string{"GOKAIJU_MUTANT=", "GOKAIJU_MUTANT=0", "GOKAIJU_MUTANT=garbage", "GOKAIJU_MUTANT=-3", "GOKAIJU_MUTANT=99999"} {
		if got := dump(t, bin, dir, env); got != original {
			t.Errorf("%s: output differs from the original build", env)
		}
	}

	sem := make(chan struct{}, max(2, runtime.NumCPU()/2))
	for _, m := range p.Mutants {
		if m.Mode == mutant.Rejected {
			continue
		}
		t.Run(strconv.Itoa(m.ID), func(t *testing.T) {
			t.Parallel()
			sem <- struct{}{}
			defer func() { <-sem }()

			overlay, err := p.Single(m)
			if err != nil {
				t.Fatal(err)
			}
			if len(overlay) != 1 {
				t.Fatalf("Single returned %d files, want 1", len(overlay))
			}
			single := filepath.Join(tmp, "single"+strconv.Itoa(m.ID)+".test")
			out, err := goTestC(dir, overlay, single)

			notViable := false
			for _, name := range v.notViable {
				if m.Line == ms[name] && m.Mode == mutant.Fallback {
					notViable = true
				}
			}
			if notViable {
				if err == nil {
					t.Fatalf("%s (line %d): Single compiled but should not", describe(m), m.Line)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s (line %d): Single does not compile: %v\n%s", describe(m), m.Line, err, out)
			}
			want := dump(t, single, dir)
			if want == original && (v.equivalent == nil || !v.equivalent(m)) {
				t.Fatalf("%s (line %d): the mutant does not change the output; the shape needs a sharper input", describe(m), m.Line)
			}
			if m.Mode == mutant.Embedded {
				if got := dump(t, bin, dir, "GOKAIJU_MUTANT="+strconv.Itoa(m.ID)); got != want {
					t.Fatalf("%s (line %d): active embedded mutant differs from the one-mutant build\n--- single\n%s--- embedded\n%s", describe(m), m.Line, want, got)
				}
			}
		})
	}
}

func TestSchemataSwitchesMutants(t *testing.T) {
	verifyPlan(t, loadShapes(t), verification{notViable: []string{"mixed", "mulzero"}, moved: "mixed"})
}

// Embedding must not add or remove a line, so that positions in test failures
// and the Locate mapping stay meaningful.
func TestSchemataKeepsLines(t *testing.T) {
	p := loadShapes(t)
	// Mixed would not compile; it does not matter for line preservation.
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	f := p.Pkg.files[0]
	out, ok := overlay[f.path]
	if !ok {
		t.Fatalf("overlay has no entry for %s: %v", f.path, keys(overlay))
	}
	if bytes.Count(out, []byte("\n")) != bytes.Count(f.src, []byte("\n")) {
		t.Fatal("line count changed")
	}
	if bytes.Equal(out, f.src) {
		t.Fatal("source was not changed")
	}
	funcLines := func(src []byte) map[string]int {
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, "x.go", src, 0)
		if err != nil {
			t.Fatalf("output does not parse: %v", err)
		}
		lines := map[string]int{}
		for _, d := range af.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				lines[fd.Name.Name] = fset.Position(fd.Name.Pos()).Line
			}
		}
		return lines
	}
	orig, got := funcLines(f.src), funcLines(out)
	for name, line := range orig {
		if got[name] != line {
			t.Errorf("func %s moved from line %d to %d", name, line, got[name])
		}
	}
}

func TestSchemataAddsHelperFileOnlyWithinThePackageDir(t *testing.T) {
	p := loadShapes(t)
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	helper, err := p.helperPath()
	if err != nil {
		t.Fatal(err)
	}
	src, ok := overlay[helper]
	if !ok {
		t.Fatalf("no helper file; keys %v", keys(overlay))
	}
	for _, want := range []string{"package shapes", `"GOKAIJU_MUTANT"`, `"GOKAIJU_COVER"`} {
		if !bytes.Contains(src, []byte(want)) {
			t.Errorf("helper lacks %s", want)
		}
	}
	for path := range overlay {
		if filepath.Dir(path) != p.Pkg.Dir {
			t.Errorf("overlay key %s is outside the package directory", path)
		}
	}
}

// Everything is recorded the first time it is reached, once, as it happens.
func TestSchemataRecordsReach(t *testing.T) {
	p := loadShapes(t)
	dir := p.Pkg.Dir
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "schemata.test")
	buildSchemata(t, p, bin)

	embedded := map[string]bool{}
	probes := map[string]bool{}
	for _, m := range p.Mutants {
		switch {
		case m.Mode == mutant.Embedded:
			embedded[mutant.CoverMutantPrefix+strconv.Itoa(m.ID)] = true
		case m.Mode == mutant.Fallback && m.Probe > 0:
			probes[mutant.CoverProbePrefix+strconv.Itoa(m.Probe)] = true
		}
	}
	read := func(path string) []string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(data))
	}

	// Whether or not a mutant is active, reaching is recorded.
	for _, active := range []string{"0", "1"} {
		cover := filepath.Join(tmp, "cover"+active)
		dump(t, bin, dir, "GOKAIJU_COVER="+cover, "GOKAIJU_MUTANT="+active)
		lines := read(cover)
		seen := map[string]bool{}
		for _, l := range lines {
			if seen[l] {
				t.Errorf("active=%s: %s recorded twice", active, l)
			}
			seen[l] = true
		}
		if active == "0" {
			for id := range embedded {
				if !seen[id] {
					t.Errorf("embedded mutant %s was reached but not recorded", id)
				}
			}
			for id := range probes {
				if !seen[id] {
					t.Errorf("probe %s was reached but not recorded", id)
				}
			}
			for l := range seen {
				if !embedded[l] && !probes[l] && !strings.HasPrefix(l, mutant.CoverTestPrefix) {
					t.Errorf("recorded %s which is neither an embedded mutant, a probe nor a test line", l)
				}
			}
		}
	}

	// Concurrent first reaches still record once.
	cover := filepath.Join(tmp, "concurrent")
	run(t, bin, dir, []string{"-test.run", "^TestConcurrent$"}, "GOKAIJU_COVER="+cover)
	lines := read(cover)
	sort.Strings(lines)
	for i := 1; i < len(lines); i++ {
		if lines[i] == lines[i-1] {
			t.Errorf("%s recorded twice under concurrency", lines[i])
		}
	}
	if len(lines) == 0 {
		t.Error("nothing recorded by the concurrent test")
	}
}

// fileListing lists the files below root with their sizes, so that two
// listings differ when a file is created or changed.
func fileListing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, path+" "+strconv.FormatInt(info.Size(), 10))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Without GOKAIJU_COVER (unset or empty) the instrumented binary writes no file
// anywhere it could: not in its working directory (the package directory) and
// not in its temporary directory.
func TestNothingIsWrittenWithoutCover(t *testing.T) {
	p := loadShapes(t)
	bin := filepath.Join(t.TempDir(), "schemata.test")
	buildSchemata(t, p, bin)

	t.Setenv("GOKAIJU_COVER", "")
	os.Unsetenv("GOKAIJU_COVER")
	for name, env := range map[string][]string{"unset": nil, "empty": {"GOKAIJU_COVER="}} {
		t.Run(name, func(t *testing.T) {
			tmpDir := t.TempDir()
			before := append(fileListing(t, p.Pkg.Dir), fileListing(t, tmpDir)...)
			env = append(env, "TMPDIR="+tmpDir, "GOKAIJU_MUTANT=1")
			if got := dump(t, bin, p.Pkg.Dir, env...); !strings.Contains(got, "PASS") {
				t.Fatalf("test binary did not pass:\n%s", got)
			}
			after := append(fileListing(t, p.Pkg.Dir), fileListing(t, tmpDir)...)
			if !reflect.DeepEqual(before, after) {
				t.Errorf("files changed:\n before %v\n after  %v", before, after)
			}
		})
	}
}

func TestProbesOfFallbackMutants(t *testing.T) {
	p := loadShapes(t)
	ms := markers(t, p)
	if _, err := p.Schemata(); err != nil {
		t.Fatal(err)
	}
	probeOf := func(marker string) int {
		for _, m := range mutantsOnLine(p, ms[marker]) {
			if m.Mode == mutant.Fallback {
				return m.Probe
			}
		}
		t.Fatalf("no fallback mutant at %s", marker)
		return -1
	}
	if got := probeOf("constdecl"); got != 0 {
		t.Errorf("package-level constant: Probe = %d, want 0", got)
	}
	seen := map[int]string{}
	for _, name := range []string{"constlocal", "mulzero", "mapinc"} {
		n := probeOf(name)
		if n <= 0 {
			t.Errorf("%s: Probe = %d, want > 0", name, n)
		}
		if other, dup := seen[n]; dup {
			t.Errorf("%s and %s share probe %d but are in different functions", name, other, n)
		}
		seen[n] = name
	}
	for _, m := range p.Mutants {
		if m.Mode != mutant.Fallback && m.Probe != 0 {
			t.Errorf("mutant %d is %v but has Probe %d", m.ID, m.Mode, m.Probe)
		}
	}
}

func TestProbeIsSharedWithinAFunction(t *testing.T) {
	// Array lengths must be constant, so the three mutants of the length stay
	// Fallback and belong to one statement.
	dir := writeModule(t, "1.25", map[string]string{
		"p.go": "package p\n\nconst Size = 4\n\nfunc F(x int) int {\n\tvar a [Size*2 + Size/2]int\n\treturn x + len(a)\n}\n\nfunc G(x int) int {\n\tvar b [Size - 1]int\n\treturn x + len(b)\n}\n",
	})
	p := loadOne(t, dir)
	var inF, inG []*mutant.Mutant
	for _, m := range p.Mutants {
		if m.Mode != mutant.Fallback {
			continue
		}
		if m.Line < 10 {
			inF = append(inF, m)
		} else {
			inG = append(inG, m)
		}
	}
	if len(inF) != 3 || len(inG) != 1 {
		t.Fatalf("want 3 and 1 fallback mutants, got %d and %d: %v", len(inF), len(inG), describeAll(p.Mutants))
	}
	if _, err := p.Schemata(); err != nil {
		t.Fatal(err)
	}
	if inF[0].Probe == 0 || inF[0].Probe != inF[1].Probe || inF[0].Probe != inF[2].Probe {
		t.Errorf("mutants in one statement: probes %d %d %d, want one shared probe", inF[0].Probe, inF[1].Probe, inF[2].Probe)
	}
	if inG[0].Probe == 0 || inG[0].Probe == inF[0].Probe {
		t.Errorf("another function: probe %d, want its own (not %d)", inG[0].Probe, inF[0].Probe)
	}
}

func describeAll(ms []*mutant.Mutant) []string {
	var out []string
	for _, m := range ms {
		out = append(out, strconv.Itoa(m.ID)+":"+describe(m))
	}
	return out
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestLocate(t *testing.T) {
	p := loadShapes(t)
	ms := markers(t, p)
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	out := string(overlay[p.Pkg.files[0].path])
	lines := strings.Split(out, "\n")
	line := ms["nested"]
	text := lines[line-1] // func Nested(a, b, c int) int { return gokaijuAddSub(a, b, ...
	colOf := func(s string) int {
		i := strings.Index(text, s)
		if i < 0 {
			t.Fatalf("%q not in %q", s, text)
		}
		return i + 1
	}
	here := mutantsOnLine(p, line) // + then *
	plus, times := here[0], here[1]

	outer := colOf("gokaijuAddSub(")
	inner := colOf("gokaijuMulDiv(")
	idsOf := func(ms []*mutant.Mutant) []int {
		var ids []int
		for _, m := range ms {
			ids = append(ids, m.ID)
		}
		return ids
	}
	check := func(name string, col int, want ...*mutant.Mutant) {
		t.Helper()
		got := p.Locate(p.Pkg.files[0].path, line, col)
		if !equalIDs(idsOf(got), idsOf(want)) {
			t.Errorf("%s: Locate(col %d) = %v, want %v", name, col, idsOf(got), idsOf(want))
		}
	}
	check("start of the outer call", outer, plus)
	check("operand a", outer+len("gokaijuAddSub("), plus)
	check("start of the inner call", inner, times, plus)
	check("operand b inside the inner call", inner+len("gokaijuMulDiv("), times, plus)
	check("before the expression", outer-1)
	check("end of the outer call is exclusive", outer+len(text[outer-1:strings.LastIndex(text, ")")+1]))

	if got := p.Locate("/elsewhere/x.go", line, outer); got != nil {
		t.Errorf("another file: got %v", idsOf(got))
	}
	if got := p.Locate(p.Pkg.files[0].path, 1, 1); got != nil {
		t.Errorf("line 1: got %v", idsOf(got))
	}

	// A mutant moved to Fallback is no longer located after the next Schemata.
	times.Mode = mutant.Fallback
	overlay, err = p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	text = strings.Split(string(overlay[p.Pkg.files[0].path]), "\n")[line-1]
	outer = colOf("gokaijuAddSub(")
	if got := p.Locate(p.Pkg.files[0].path, line, outer); !equalIDs(idsOf(got), idsOf([]*mutant.Mutant{plus})) {
		t.Errorf("after moving: got %v, want only %d", idsOf(got), plus.ID)
	}
	if times.Probe == 0 {
		t.Error("moved mutant has no probe")
	}
}

// Two mutants of one relational operator share a call; moving one keeps the
// other embedded and the source compilable.
func TestLocateMovingOneOfTwoMutantsOfAComparison(t *testing.T) {
	p := loadShapes(t)
	line := markers(t, p)["nan"]
	here := mutantsOnLine(p, line)
	boundary, negation := here[0], here[1]
	if boundary.Type != mutant.ConditionalsBoundary || negation.Type != mutant.ConditionalsNegation {
		t.Fatalf("unexpected order: %v", describeAll(here))
	}
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Split(string(overlay[p.Pkg.files[0].path]), "\n")[line-1]
	col := strings.Index(text, "gokaijuLt(") + 1
	got := p.Locate(p.Pkg.files[0].path, line, col)
	if len(got) != 2 || got[0] != boundary || got[1] != negation {
		t.Fatalf("Locate = %v, want both mutants by ID", describeAll(got))
	}

	boundary.Mode = mutant.Fallback
	overlay, err = p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	text = strings.Split(string(overlay[p.Pkg.files[0].path]), "\n")[line-1]
	if !strings.Contains(text, ", 0, "+strconv.Itoa(negation.ID)+") == gokaijuTrue)") {
		t.Errorf("remaining mutant not passed alone: %s", text)
	}
	negation.Mode = mutant.Fallback
	overlay, err = p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	text = strings.Split(string(overlay[p.Pkg.files[0].path]), "\n")[line-1]
	if strings.Contains(text, "gokaijuLt") {
		t.Errorf("no embedded mutant left but the call remains: %s", text)
	}
}

func equalIDs(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSingleReplacesTheOperatorToken(t *testing.T) {
	p := loadShapes(t)
	ms := markers(t, p)
	f := p.Pkg.files[0]
	for _, name := range []string{"untyped", "nan", "dec", "negate", "constdecl"} {
		for _, m := range mutantsOnLine(p, ms[name]) {
			overlay, err := p.Single(m)
			if err != nil {
				t.Fatal(err)
			}
			if len(overlay) != 1 {
				t.Fatalf("%s: %d files, want only the mutated one", name, len(overlay))
			}
			got := string(overlay[f.path])
			want := string(f.src)
			at := offsetOf(f.src, m.Line, m.Column)
			want = want[:at] + m.Replacement + want[at+len(m.Original):]
			if got != want {
				t.Errorf("%s: %s: output is not the source with the token replaced", name, describe(m))
			}
			if helper, _ := p.helperPath(); overlay[helper] != nil {
				t.Errorf("%s: Single must not add the helper file", name)
			}
		}
	}
	other := &mutant.Mutant{ID: 1}
	if _, err := p.Single(other); err == nil {
		t.Error("Single of a foreign mutant should fail")
	}
}

func offsetOf(src []byte, line, col int) int {
	off := 0
	for i := 1; i < line; i++ {
		off += bytes.IndexByte(src[off:], '\n') + 1
	}
	return off + col - 1
}

// "a+-b" and "a-+b" must not turn into "a++b" / "a--b" when a token is swapped.
func TestSingleKeepsTokensApart(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go": "package p\n\nfunc F(a, b int) int { return a+-b }\n\nfunc G(a, b int) int { return a-+b }\n\nfunc H(a, b int) int { return a - -b }\n",
	})
	p := loadOne(t, dir)
	if len(p.Mutants) != 5 { // F: + and unary -; G: binary -; H: binary - and unary -
		t.Fatalf("got %d mutants: %v", len(p.Mutants), describeAll(p.Mutants))
	}
	for _, m := range p.Mutants {
		overlay, err := p.Single(m)
		if err != nil {
			t.Fatal(err)
		}
		src := overlay[m.File]
		if _, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0); err != nil {
			t.Errorf("%s at %d:%d gives unparsable source: %v\n%s", describe(m), m.Line, m.Column, err, src)
		}
		if bytes.Contains(src, []byte("a++b")) || bytes.Contains(src, []byte("a--b")) {
			t.Errorf("%s: tokens fused:\n%s", describe(m), src)
		}
	}
}

// A module that declares an old language version must still accept the
// generics in the embedded calls.
func TestSchemataInOldLanguageModule(t *testing.T) {
	dir := writeModule(t, "1.16", map[string]string{
		"p.go":      "package p\n\nfunc F(a, b int) int {\n\tif a < b {\n\t\treturn a + 1\n\t}\n\treturn b * 2\n}\n\nvar Sum = F(1, 2) - 1\n",
		"p_test.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDump(t *testing.T) { fmt.Println(F(1, 2), F(3, 2), Sum) }\n",
	})
	p := loadOne(t, dir)
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "old.test")
	if moved := buildSchemata(t, p, bin); len(moved) != 0 {
		t.Errorf("nothing should need to move to Fallback, moved %v", describeAll(moved))
	}
	base := dump(t, bin, p.Pkg.Dir)
	if strings.TrimSpace(strings.SplitN(base, "\n", 2)[0]) != "2 4 1" {
		t.Fatalf("unexpected baseline output %q", base)
	}
	changed := 0
	for _, m := range p.Mutants {
		if dump(t, bin, p.Pkg.Dir, "GOKAIJU_MUTANT="+strconv.Itoa(m.ID)) != base {
			changed++
		}
	}
	if changed == 0 {
		t.Error("no mutant changed the output")
	}
}

// The embedded calls must keep package-level mutants working: the helper state
// is loaded on first use, also while package variables are being initialised.
func TestSchemataPackageLevelMutantTakesEffect(t *testing.T) {
	p := loadShapes(t)
	ms := markers(t, p)
	m := mutantsOnLine(p, ms["init"])[0]
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "schemata.test")
	buildSchemata(t, p, bin)
	got := dump(t, bin, p.Pkg.Dir, "GOKAIJU_MUTANT="+strconv.Itoa(m.ID))
	if !strings.Contains(got, "init: 4 ") { // 7 - 3
		t.Errorf("package-level mutant did not take effect:\n%s", got)
	}
}

// In a module below go1.21 the embedded build gets -lang=go1.21 from
// CompilerFlags instead of edits to the source, so every file keeps its line
// numbers: runtime.Caller sees the same lines as in the original build, also in
// files with //go:build and legacy // +build constraints.
func TestSchemataKeepsRuntimeLinesInOldLanguageModule(t *testing.T) {
	body := func(name, op string) string {
		return "\nfunc " + name + "(a int) (int, int) {\n\t_, _, line, _ := runtime.Caller(0)\n\treturn a " + op + " 1, line\n}\n"
	}
	dir := writeModule(t, "1.16", map[string]string{
		"plain.go":  "package p\n\nimport \"runtime\"\n" + body("Plain", "+"),
		"tagged.go": "// Copyright.\n\n//go:build !windows\n\npackage p\n\nimport \"runtime\"\n" + body("Tagged", "*"),
		"legacy.go": "// +build !windows\n\npackage p\n\nimport \"runtime\"\n" + body("Legacy", "-"),
		"p_test.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDump(t *testing.T) { fmt.Println(Plain(1)); fmt.Println(Tagged(2)); fmt.Println(Legacy(3)) }\n",
	})
	p := loadOne(t, dir)
	if got := p.CompilerFlags(); len(got) != 1 || got[0] != "-lang=go1.21" {
		t.Fatalf("CompilerFlags = %v, want [-lang=go1.21]", got)
	}
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Pkg.files {
		out := overlay[f.path]
		if bytes.Contains(out, []byte("go1.21")) || bytes.Count(out, []byte("\n")) != bytes.Count(f.src, []byte("\n")) {
			t.Errorf("%s: source was altered beyond the embedded calls:\n%s", filepath.Base(f.path), out)
		}
		if !bytes.HasPrefix(out, f.src[:bytes.Index(f.src, []byte("package"))]) {
			t.Errorf("%s: header changed:\n%s", filepath.Base(f.path), out)
		}
	}
	if helper, _ := p.helperPath(); bytes.Contains(overlay[helper], []byte("//go:build")) {
		t.Error("the helper file must not carry a build constraint")
	}
	for _, m := range p.Mutants {
		if m.Mode != mutant.Embedded {
			t.Errorf("%s mutant is %v, want Embedded", filepath.Base(m.File), m.Mode)
		}
	}

	tmp := t.TempDir()
	plain := filepath.Join(tmp, "plain.test")
	if out, err := goTestC(dir, nil, plain); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := dump(t, plain, p.Pkg.Dir)
	bin := filepath.Join(tmp, "old.test")
	if moved := buildSchemata(t, p, bin); len(moved) != 0 {
		t.Errorf("moved %v", describeAll(moved))
	}
	if got := dump(t, bin, p.Pkg.Dir); got != want {
		t.Errorf("embedded build differs from the original:\n--- original\n%s--- embedded\n%s", want, got)
	}
}
