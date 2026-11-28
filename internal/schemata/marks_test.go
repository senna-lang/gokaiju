package schemata

// Tests for the per-test sections of the reach recording and for the marks
// that open them.

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

const sectionsSource = `package p

var Init = add(1, 2)

func add(a, b int) int { return a + b } // M:add

func Work(n int) int { return n * 2 } // M:work
`

const sectionsTests = `package p

import (
	"os"
	"sync"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestA(t *testing.T) { _ = Work(1) }

func TestB(t *testing.T) {
	_ = Work(2)
	_ = Work(3)
}

func TestSpin(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = Work(j)
			}
		}()
	}
	wg.Wait()
}

func TestIdle(t *testing.T) {}
`

// siteID is the ID of the mutant on the line of a marker.
func siteID(t *testing.T, p *Plan, marker string) int {
	t.Helper()
	ms := mutantsOnLine(p, markers(t, p)[marker])
	if len(ms) == 0 {
		t.Fatalf("no mutant at %s", marker)
	}
	return ms[0].ID
}

func coverFile(t *testing.T, bin, dir string, env ...string) []string {
	t.Helper()
	cover := filepath.Join(t.TempDir(), "cover")
	run(t, bin, dir, nil, append([]string{"GOKAIJU_COVER=" + cover}, env...)...)
	data, _ := os.ReadFile(cover)
	return strings.Fields(string(data))
}

// Each site is recorded once per test, not once per process: the cover file
// reads init reach, then a test line and the sites that test reached, and so
// on. Reach during package initialisation comes before the first test line.
func TestReachIsRecordedPerTest(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{"p.go": sectionsSource, "p_test.go": sectionsTests})
	p := loadOne(t, dir)
	bin := filepath.Join(t.TempDir(), "sections.test")
	buildSchemata(t, p, bin)
	if !p.MarksTests() {
		t.Fatal("MarksTests = false, want true")
	}
	add, work := "m"+strconv.Itoa(siteID(t, p, "add")), "m"+strconv.Itoa(siteID(t, p, "work"))

	lines := coverFile(t, bin, p.Pkg.Dir)
	var head []string
	for _, l := range lines {
		if strings.HasPrefix(l, mutant.CoverTestPrefix) {
			break
		}
		head = append(head, l)
	}
	if strings.Join(head, " ") != add {
		t.Errorf("before the first test line: %v, want [%s] (reach during initialisation)", head, add)
	}

	// Per section: the test line, then the sites it reached.
	sections := map[string][]string{}
	var cur string
	var order []string
	for _, l := range lines[len(head):] {
		if strings.HasPrefix(l, mutant.CoverTestPrefix) {
			cur = l
			order = append(order, l)
			sections[cur] = nil
			continue
		}
		sections[cur] = append(sections[cur], l)
	}
	if want := "tTestA tTestB tTestSpin tTestIdle"; strings.Join(order, " ") != want {
		t.Fatalf("test lines %v, want %q", order, want)
	}
	for _, name := range []string{"tTestA", "tTestB"} {
		if got := strings.Join(sections[name], " "); got != work {
			t.Errorf("section %s: %q, want exactly %s once", name, got, work)
		}
	}
	// Goroutines reaching the site together may write it more than once, but
	// each section has it.
	if got := sections["tTestSpin"]; len(got) == 0 || got[0] != work {
		t.Errorf("section tTestSpin: %v, want it to contain %s", got, work)
	}
	for _, l := range sections["tTestSpin"] {
		if l != work {
			t.Errorf("section tTestSpin: unexpected %s", l)
		}
	}
	if got := sections["tTestIdle"]; len(got) != 0 {
		t.Errorf("section tTestIdle: %v, want nothing", got)
	}
}

// Marks go on the same line as the opening brace: nothing moves.
func TestMarksKeepLinesAndBehaviour(t *testing.T) {
	src := "package p\n\nfunc Work(n int) int { return n * 2 }\n"
	tests := "package p\n\nimport (\n\t\"fmt\"\n\t\"runtime\"\n\t\"testing\"\n)\n\n" +
		"func TestLine(t *testing.T) {\n\t_, _, line, _ := runtime.Caller(0)\n\tfmt.Println(\"line\", line, Work(21))\n}\n\n" +
		"func TestFirstLineBody(t *testing.T) { _, _, line, _ := runtime.Caller(0); fmt.Println(\"line2\", line) }\n"
	dir := writeModule(t, "1.25", map[string]string{"p.go": src, "p_test.go": tests})
	p := loadOne(t, dir)
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	if !p.MarksTests() {
		t.Fatal("MarksTests = false, want true")
	}
	testPath := filepath.Join(p.Pkg.Dir, "p_test.go")
	marked, ok := overlay[testPath]
	if !ok {
		t.Fatalf("overlay lacks the test file: %v", keys(overlay))
	}
	if bytes.Count(marked, []byte("\n")) != strings.Count(tests, "\n") {
		t.Error("line count of the test file changed")
	}
	if !bytes.Contains(marked, []byte(`func TestLine(t *testing.T) {gokaijuTest("TestLine"); `)) {
		t.Errorf("mark not right after the brace:\n%s", marked)
	}

	tmp := t.TempDir()
	plain := filepath.Join(tmp, "plain.test")
	if out, err := goTestC(p.Pkg.Dir, nil, plain); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := run(t, plain, p.Pkg.Dir, nil)
	bin := filepath.Join(tmp, "marked.test")
	buildSchemata(t, p, bin)
	if got := run(t, bin, p.Pkg.Dir, nil); got != want {
		t.Errorf("without GOKAIJU_COVER the marked binary differs:\n--- original\n%s--- marked\n%s", want, got)
	}
	if got := run(t, bin, p.Pkg.Dir, nil, "GOKAIJU_COVER="+filepath.Join(tmp, "c")); got != want {
		t.Errorf("with GOKAIJU_COVER the output differs:\n--- original\n%s--- marked\n%s", want, got)
	}
	// The switch still works with marked tests.
	if got := run(t, bin, p.Pkg.Dir, nil, "GOKAIJU_MUTANT=1"); !strings.Contains(got, "line 10 ") || strings.Contains(got, "42") {
		t.Errorf("mutant 1 (n*2 -> n/2) did not take effect or the lines moved:\n%s", got)
	}
}

// Packages whose tests cannot all be marked are left alone: MarksTests is
// false, and the overlay has no test file.
func TestMarksTestsIsFalseWhenTestsCannotAllBeMarked(t *testing.T) {
	src := "package p\n\nfunc Work(n int) int { return n * 2 }\n"
	head := "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ = os.Args\n\n"
	cases := map[string]map[string]string{
		"external test package": {
			"p_test.go": head + "func TestA(t *testing.T) { _ = Work(1) }\n",
			"x_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/tmpmod\"\n)\n\nfunc TestX(t *testing.T) { _ = p.Work(1) }\n",
		},
		"example": {
			"p_test.go": head + "func TestA(t *testing.T) { _ = Work(1) }\n\nfunc ExampleWork() { _ = os.Args }\n",
		},
		"fuzz": {
			"p_test.go": head + "func TestA(t *testing.T) { _ = Work(1) }\n\nfunc FuzzWork(f *testing.F) { f.Add(1); f.Fuzz(func(t *testing.T, n int) { _ = Work(n) }) }\n",
		},
		"parallel": {
			"p_test.go": head + "func TestA(t *testing.T) { t.Parallel(); _ = Work(1) }\n",
		},
		"parallel subtest": {
			"p_test.go": head + "func TestA(t *testing.T) { t.Run(\"s\", func(t *testing.T) { t.Parallel() }) }\n",
		},
		"TestMain runs twice": {
			"p_test.go": head + "func TestMain(m *testing.M) { a := m.Run(); b := m.Run(); os.Exit(a + b) }\n\nfunc TestA(t *testing.T) { _ = Work(1) }\n",
		},
		"TestMain runs in a loop": {
			"p_test.go": head + "func TestMain(m *testing.M) {\n\tfor i := 0; i < 2; i++ {\n\t\tm.Run()\n\t}\n\tos.Exit(0)\n}\n\nfunc TestA(t *testing.T) { _ = Work(1) }\n",
		},
		"TestMain never runs the tests": {
			"p_test.go": head + "func TestMain(m *testing.M) { os.Exit(0) }\n\nfunc TestA(t *testing.T) { _ = Work(1) }\n",
		},
		"a test calls another": {
			"p_test.go": head + "func TestA(t *testing.T) { _ = Work(1) }\n\nfunc TestB(t *testing.T) { TestA(t) }\n",
		},
		"no tests at all": {
			"p_test.go": "package p\n\nimport \"testing\"\n\nfunc helper(t *testing.T) {}\n",
		},
		"testing imported with a dot": {
			"p_test.go": "package p\n\nimport . \"testing\"\n\nfunc TestA(t *T) { _ = Work(1) }\n",
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			files["p.go"] = src
			dir := writeModule(t, "1.25", files)
			p := loadOne(t, dir)
			overlay, err := p.Schemata()
			if err != nil {
				t.Fatal(err)
			}
			if p.MarksTests() {
				t.Error("MarksTests = true, want false")
			}
			for path := range overlay {
				if strings.HasSuffix(path, "_test.go") {
					t.Errorf("overlay contains the test file %s", path)
				}
			}
			if got := p.CompilerFlags(); got != nil {
				t.Errorf("CompilerFlags = %v", got)
			}
		})
	}
}

// Marking must survive packages that declare the names the helper imports, and
// tests whose names look like them.
func TestMarksSurviveCollidingNames(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go": "package p\n\ntype atomic int\n\nvar os = 3\n\nfunc cmp(a, b int) int { return a - b }\n\nfunc sync() int { return 4 }\n\n" +
			"func Calc(a, b int) int { return cmp(a, b) + os + sync() }\n",
		"p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestCmp(t *testing.T) { _ = Calc(1, 2) }\n\nfunc TestOs(t *testing.T) { _ = Calc(3, 4) }\n\nfunc TestAtomic(t *testing.T) { _ = atomic(1) }\n\nfunc TestGokaijuTest(t *testing.T) { _ = Calc(5, 6) }\n",
	})
	p := loadOne(t, dir)
	bin := filepath.Join(t.TempDir(), "collide.test")
	buildSchemata(t, p, bin)
	if !p.MarksTests() {
		t.Fatal("MarksTests = false, want true")
	}
	lines := coverFile(t, bin, p.Pkg.Dir)
	var tests []string
	for _, l := range lines {
		if strings.HasPrefix(l, mutant.CoverTestPrefix) {
			tests = append(tests, l)
		}
	}
	if want := "tTestCmp tTestOs tTestAtomic tTestGokaijuTest"; strings.Join(tests, " ") != want {
		t.Errorf("test lines %v, want %q", tests, want)
	}
}

// Tests are still marked when testing is imported under another name, and a
// function that only starts like a test (Testdata) is not taken for one.
func TestMarksTestsWithARenamedImportAndLookalikeNames(t *testing.T) {
	dir := writeModule(t, "1.25", map[string]string{
		"p.go":      "package p\n\nfunc Work(n int) int { return n * 2 }\n",
		"p_test.go": "package p\n\nimport tt \"testing\"\n\nfunc Testdata() int { return 1 }\n\nfunc TestA(t *tt.T) { _ = Work(Testdata()) }\n",
	})
	p := loadOne(t, dir)
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	if !p.MarksTests() {
		t.Fatal("MarksTests = false, want true")
	}
	marked := string(overlay[filepath.Join(p.Pkg.Dir, "p_test.go")])
	if !strings.Contains(marked, `func TestA(t *tt.T) {gokaijuTest("TestA"); `) {
		t.Errorf("TestA is not marked:\n%s", marked)
	}
	if strings.Contains(marked, `gokaijuTest("Testdata")`) {
		t.Errorf("Testdata is marked as a test:\n%s", marked)
	}
}
