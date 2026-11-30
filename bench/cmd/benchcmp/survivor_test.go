package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	survivorModule = "module example.com/survivor\n\ngo 1.21\n"
	survivorAdd    = "package survivor\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Less(a, b int) bool { return a < b }\n\nfunc Neg(a int) int { return -a }\n"
	survivorInc    = "package sub\n\nfunc Inc(i int) int {\n\ti++\n\treturn i\n}\n"
	// The existing test is weak: 0+0 and 0-0 are the same.
	survivorWeakExisting = "package survivor\n\nimport \"testing\"\n\nfunc TestAddZero(t *testing.T) {\n\tif Add(0, 0) != 0 {\n\t\tt.Fatal(\"Add(0, 0)\")\n\t}\n}\n"
	survivorStrongTest   = "package survivor\n\nimport \"testing\"\n\nfunc TestAddStrong(t *testing.T) {\n\tif got := Add(2, 3); got != 5 {\n\t\tt.Fatalf(\"Add(2, 3) = %d, want 5\", got)\n\t}\n}\n"
	survivorWeakTest     = "package survivor\n\nimport \"testing\"\n\nfunc TestAddWeak(t *testing.T) {\n\tif got := Add(0, 0); got != 0 {\n\t\tt.Fatalf(\"Add(0, 0) = %d, want 0\", got)\n\t}\n}\n"
)

// survivorWrite writes root/rel, creating its directories.
func survivorWrite(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// survivorFixture is a tiny module with a weak test.
func survivorFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	survivorWrite(t, dir, "go.mod", survivorModule)
	survivorWrite(t, dir, "add.go", survivorAdd)
	survivorWrite(t, dir, "add_test.go", survivorWeakExisting)
	survivorWrite(t, dir, "sub/inner.go", survivorInc)
	return dir
}

// opCol is the 1-based byte column of the first op on the 1-based line of src.
func opCol(t *testing.T, src string, line int, op string) int {
	t.Helper()
	text := strings.Split(src, "\n")[line-1]
	i := strings.Index(text, op)
	if i < 0 {
		t.Fatalf("no %q on line %d: %q", op, line, text)
	}
	return i + 1
}

type survivorMut struct {
	file        string
	line        int
	typ, status string
	col         int
}

// survivorReport makes a gokaiju report of the given mutants.
func survivorReport(t *testing.T, muts ...survivorMut) string {
	t.Helper()
	type mutation struct {
		Type   string `json:"type"`
		Status string `json:"status"`
		Line   int    `json:"line"`
		Column int    `json:"column"`
	}
	type fileEntry struct {
		FileName  string     `json:"file_name"`
		Mutations []mutation `json:"mutations"`
	}
	var files []*fileEntry
	for _, m := range muts {
		var f *fileEntry
		for _, c := range files {
			if c.FileName == m.file {
				f = c
			}
		}
		if f == nil {
			f = &fileEntry{FileName: m.file}
			files = append(files, f)
		}
		f.Mutations = append(f.Mutations, mutation{m.typ, m.status, m.line, m.col})
	}
	data, err := json.Marshal(map[string]any{"go_module": "example.com/survivor", "files": files})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSurvivorListStability(t *testing.T) {
	src := survivorFixture(t)
	addCol := opCol(t, survivorAdd, 3, "+")
	lessCol := opCol(t, survivorAdd, 5, "<")
	negCol := opCol(t, survivorAdd, 7, "-")
	incCol := opCol(t, survivorInc, 4, "++")
	r1 := survivorReport(t,
		survivorMut{"add.go", 3, "ARITHMETIC_BASE", "LIVED", addCol},
		survivorMut{"add.go", 5, "CONDITIONALS_BOUNDARY", "LIVED", lessCol},
		survivorMut{"add.go", 5, "CONDITIONALS_NEGATION", "LIVED", lessCol},
		survivorMut{"add.go", 7, "INVERT_NEGATIVES", "KILLED", negCol},
		survivorMut{"sub/inner.go", 4, "INCREMENT_DECREMENT", "LIVED", incCol},
	)
	// The second report kills the boundary mutant and has no inc/dec mutant.
	r2 := survivorReport(t,
		survivorMut{"add.go", 3, "ARITHMETIC_BASE", "LIVED", addCol},
		survivorMut{"add.go", 5, "CONDITIONALS_BOUNDARY", "KILLED", lessCol},
		survivorMut{"add.go", 5, "CONDITIONALS_NEGATION", "LIVED", lessCol},
		survivorMut{"add.go", 7, "INVERT_NEGATIVES", "KILLED", negCol},
	)
	work := t.TempDir()
	rep1 := write(t, work, "run1.json", r1)
	rep2 := write(t, work, "run2.json", r2)
	out := filepath.Join(work, "survivors.json")
	args := []string{"survivor-list", "-dir", src, "-target", "fx", "-commit", "abc123", "-out", out, "-report", rep1, "-report", rep2}

	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr, newGoTest); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got survivorList
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	mut := func(file string, line, col int, typ, from, to, srcLine, mutLine string, lived int) survivorMutant {
		stability := survivorUnstable
		if lived == 2 {
			stability = survivorStable
		}
		id := "fx/" + strings.ReplaceAll(file, "/", "-") + "-L" + itoa(line) + "-C" + itoa(col) + "-" + typ
		return survivorMutant{ID: id, File: file, Line: line, Column: col, Type: typ, Original: from, Replacement: to,
			SourceLine: srcLine, MutatedLine: mutLine, LivedIn: lived, Of: 2, Stability: stability}
	}
	want := survivorList{
		Target: "fx", Commit: "abc123", DirNote: "source path is informational",
		Reports: []string{"run1.json", "run2.json"},
		Mutants: []survivorMutant{
			mut("add.go", 3, addCol, "ARITHMETIC_BASE", "+", "-", "func Add(a, b int) int { return a + b }", "func Add(a, b int) int { return a - b }", 2),
			mut("add.go", 5, lessCol, "CONDITIONALS_BOUNDARY", "<", "<=", "func Less(a, b int) bool { return a < b }", "func Less(a, b int) bool { return a <= b }", 1),
			mut("add.go", 5, lessCol, "CONDITIONALS_NEGATION", "<", ">=", "func Less(a, b int) bool { return a < b }", "func Less(a, b int) bool { return a >= b }", 2),
			mut("sub/inner.go", 4, incCol, "INCREMENT_DECREMENT", "++", "--", "i++", "i--", 1),
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("survivor list = %+v\nwant %+v", got, want)
	}
	if !strings.Contains(stdout.String(), "survivors: 4 (stable 2, unstable 2) in 2 reports") {
		t.Errorf("stdout = %q", stdout.String())
	}

	// A single report makes every survivor stable.
	one := filepath.Join(work, "one.json")
	if code := run([]string{"survivor-list", "-dir", src, "-target", "fx", "-commit", "abc123", "-out", one, "-report", rep2}, &stdout, &stderr, newGoTest); code != 0 {
		t.Fatalf("one report: exit %d, stderr: %s", code, stderr.String())
	}
	data, _ = os.ReadFile(one)
	got = survivorList{}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Mutants) != 2 || got.Mutants[0].Stability != survivorStable || got.Mutants[1].Stability != survivorStable {
		t.Errorf("one report: %+v", got.Mutants)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestSurvivorListRefusals(t *testing.T) {
	src := survivorFixture(t)
	work := t.TempDir()
	addCol := opCol(t, survivorAdd, 3, "+")
	good := write(t, work, "good.json", survivorReport(t, survivorMut{"add.go", 3, "ARITHMETIC_BASE", "LIVED", addCol}))
	bad := write(t, work, "bad.json", survivorReport(t, survivorMut{"add.go", 3, "ARITHMETIC_BASE", "LIVED", addCol + 1}))
	list := func(out string, extra ...string) ([]string, int, string) {
		args := append([]string{"survivor-list", "-dir", src, "-target", "fx", "-commit", "abc", "-out", out}, extra...)
		var stdout, stderr bytes.Buffer
		return args, run(args, &stdout, &stderr, newGoTest), stderr.String()
	}

	// An existing output file is never overwritten.
	existing := write(t, work, "existing.json", "keep me")
	if _, code, msg := list(existing, "-report", good); code != 2 || !strings.Contains(msg, "never overwritten") {
		t.Errorf("existing out: exit %d, stderr %q", code, msg)
	}
	if got, _ := os.ReadFile(existing); string(got) != "keep me" {
		t.Errorf("existing out was changed to %q", got)
	}

	// A mutant that cannot be applied fails and leaves no file.
	missing := filepath.Join(work, "missing.json")
	if _, code, msg := list(missing, "-report", bad); code != 2 || !strings.Contains(msg, "no operator") {
		t.Errorf("unappliable mutant: exit %d, stderr %q", code, msg)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("a failed run left an output file")
	}

	// The same report twice would count as two independent runs.
	if _, code, msg := list(filepath.Join(work, "dup.json"), "-report", good, "-report", good); code != 2 || !strings.Contains(msg, "twice") {
		t.Errorf("duplicate report: exit %d, stderr %q", code, msg)
	}
	// No report at all.
	if _, code, _ := list(filepath.Join(work, "none.json")); code != 2 {
		t.Errorf("no report: exit %d, want 2", code)
	}
}

// survivorCheckArgs is a survivor-check command line for the Add mutant.
func survivorCheckArgs(t *testing.T, dir, test, run, out string) []string {
	t.Helper()
	return []string{"survivor-check", "-dir", dir, "-pkg", ".", "-file", "add.go", "-line", "3",
		"-col", itoa(opCol(t, survivorAdd, 3, "+")), "-type", "ARITHMETIC_BASE", "-test", test, "-run", run, "-out", out, "-timeout", "120s"}
}

func exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

// flagIndex is the index of the value of flag in args.
func flagIndex(t *testing.T, args []string, flag string) int {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return i + 1
		}
	}
	t.Fatalf("no %s in %v", flag, args)
	return 0
}

func readEvidence(t *testing.T, out string) survivorEvidence {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, "evidence.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ev survivorEvidence
	if err := json.Unmarshal(data, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestSurvivorCheckStrongTest(t *testing.T) {
	src := survivorFixture(t)
	staged := survivorWrite(t, t.TempDir(), "add_strong_test.go", survivorStrongTest)
	out := filepath.Join(t.TempDir(), "evidence", "strong")

	var stdout, stderr bytes.Buffer
	code := run(survivorCheckArgs(t, src, staged, "^TestAddStrong$", out), &stdout, &stderr, newGoTest)
	if code != 0 {
		t.Fatalf("exit %d, stdout: %s stderr: %s", code, stdout.String(), stderr.String())
	}
	ev := readEvidence(t, out)
	if !ev.Demonstrated {
		t.Fatalf("not demonstrated: %s\noriginal: %+v\nmutant: %+v", ev.Reason, ev.Original, ev.Mutant)
	}
	sum := sha256.Sum256([]byte(survivorStrongTest))
	if ev.TestSHA256 != hex.EncodeToString(sum[:]) || ev.TestFile != "add_strong_test.go" {
		t.Errorf("test = %s %s", ev.TestFile, ev.TestSHA256)
	}
	if ev.File != "add.go" || ev.Line != 3 || ev.Type != "ARITHMETIC_BASE" || ev.OriginalOperator != "+" || ev.ReplacementOp != "-" {
		t.Errorf("mutant = %+v", ev)
	}
	if ev.RunRegex != "^TestAddStrong$" || ev.Pkg != "." || !strings.HasPrefix(ev.GoVersion, "go version go") {
		t.Errorf("run = %q %q %q", ev.RunRegex, ev.Pkg, ev.GoVersion)
	}
	if ev.GoFlags != os.Getenv("GOFLAGS") || ev.GoToolchain != os.Getenv("GOTOOLCHAIN") {
		t.Errorf("env = %q %q", ev.GoFlags, ev.GoToolchain)
	}
	if ev.Original.Exit != 0 || !contains(ev.Original.PassedTests, "TestAddStrong") || len(ev.Original.FailedTests) != 0 {
		t.Errorf("original = %+v", ev.Original)
	}
	if ev.Mutant.Exit == 0 || !contains(ev.Mutant.FailedTests, "TestAddStrong") || ev.Mutant.BuildFailed || ev.Mutant.TimedOut {
		t.Errorf("mutant = %+v", ev.Mutant)
	}
	if ev.Original.Command[0] != "go" || ev.Original.Log != "original.log" || ev.Mutant.Log != "mutant.log" {
		t.Errorf("commands = %v %v", ev.Original.Command, ev.Mutant.Command)
	}
	for _, name := range []string{"original.log", "mutant.log", "overlay-original.json", "overlay-mutant.json", "mutated_source.go.txt", "add_strong_test.go.txt"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("evidence is missing %s", name)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(out, "mutated_source.go.txt")); !strings.Contains(string(got), "return a - b") {
		t.Errorf("mutated source = %q", got)
	}
	if log, _ := os.ReadFile(filepath.Join(out, "mutant.log")); !strings.Contains(string(log), "--- FAIL: TestAddStrong") {
		t.Errorf("mutant log = %q", log)
	}
	if _, err := os.Stat(filepath.Join(out, "add_strong_test.go")); err == nil {
		t.Error("evidence copy kept a _test.go name, which the repository's own go test ./... would compile")
	}

	// The source tree is untouched.
	if got, _ := os.ReadFile(filepath.Join(src, "add.go")); string(got) != survivorAdd {
		t.Error("add.go was modified")
	}
	if _, err := os.Stat(filepath.Join(src, "add_strong_test.go")); err == nil {
		t.Error("the added test was written into the source tree")
	}
}

func TestSurvivorCheckWeakTest(t *testing.T) {
	src := survivorFixture(t)
	staged := survivorWrite(t, t.TempDir(), "add_weak_test.go", survivorWeakTest)
	out := filepath.Join(t.TempDir(), "weak")

	var stdout, stderr bytes.Buffer
	code := run(survivorCheckArgs(t, src, staged, "^TestAddWeak$", out), &stdout, &stderr, newGoTest)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stdout: %s stderr: %s", code, stdout.String(), stderr.String())
	}
	ev := readEvidence(t, out)
	if ev.Demonstrated || !strings.Contains(ev.Reason, "does not detect the mutant") {
		t.Errorf("demonstrated = %t, reason = %q", ev.Demonstrated, ev.Reason)
	}
	if ev.Original.Exit != 0 || !contains(ev.Original.PassedTests, "TestAddWeak") || ev.Mutant.Exit != 0 {
		t.Errorf("original = %+v, mutant = %+v", ev.Original, ev.Mutant)
	}
	if !strings.Contains(stdout.String(), "demonstrated: false") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestSurvivorCheckRefusals(t *testing.T) {
	src := survivorFixture(t)
	staging := t.TempDir()
	strong := survivorWrite(t, staging, "add_strong_test.go", survivorStrongTest)
	sameName := survivorWrite(t, staging, "other/add_test.go", survivorStrongTest) // add_test.go exists in src
	notTest := survivorWrite(t, staging, "strong.go", survivorStrongTest)
	root := t.TempDir()

	for _, tc := range []struct {
		name string
		args func(out string) []string
		want string
	}{
		{"existing destination", func(out string) []string { return survivorCheckArgs(t, src, sameName, "^TestAddStrong$", out) }, "exists"},
		{"not a test file", func(out string) []string { return survivorCheckArgs(t, src, notTest, "^TestAddStrong$", out) }, "_test.go"},
		{"out inside the source tree", func(string) []string {
			return survivorCheckArgs(t, src, strong, "^TestAddStrong$", filepath.Join(src, "evidence"))
		}, "inside -dir"},
		{"no operator at the position", func(out string) []string {
			a := survivorCheckArgs(t, src, strong, "^TestAddStrong$", out)
			a[flagIndex(t, a, "-line")] = "1"
			return a
		}, "no operator"},
		{"file outside the source", func(out string) []string {
			a := survivorCheckArgs(t, src, strong, "^TestAddStrong$", out)
			a[flagIndex(t, a, "-file")] = "../add.go"
			return a
		}, "below -dir"},
		{"source is not a directory", func(out string) []string {
			a := survivorCheckArgs(t, src, strong, "^TestAddStrong$", out)
			a[flagIndex(t, a, "-dir")] = filepath.Join(src, "add.go")
			return a
		}, "not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args(filepath.Join(root, strings.ReplaceAll(tc.name, " ", "-")))
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr, newGoTest); code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d, stderr %q, want exit 2 mentioning %q", code, stderr.String(), tc.want)
			}
			if out := args[flagIndex(t, args, "-out")]; exists(out) {
				t.Errorf("a refused run created %s", out)
			}
		})
	}

	// An existing -out is never reused.
	existing := filepath.Join(root, "existing")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(survivorCheckArgs(t, src, strong, "^TestAddStrong$", existing), &stdout, &stderr, newGoTest); code != 2 || !strings.Contains(stderr.String(), "exists") {
		t.Errorf("existing out: exit %d, stderr %q", code, stderr.String())
	}
	if entries, _ := os.ReadDir(existing); len(entries) != 0 {
		t.Errorf("an existing out directory was written to: %v", entries)
	}
	if got, _ := os.ReadFile(filepath.Join(src, "add_test.go")); string(got) != survivorWeakExisting {
		t.Error("the existing test was modified")
	}
}

func TestSurvivorReadsGoTestOutput(t *testing.T) {
	const pass = "=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestB\n=== RUN   TestB/sub\n    --- PASS: TestB/sub (0.00s)\n--- PASS: TestB (0.00s)\nPASS\nok  \tx\t0.1s\n"
	const fail = "=== RUN   TestA\n    a_test.go:5: boom\n--- FAIL: TestA (0.00s)\nFAIL\nFAIL\tx\t0.2s\nFAIL\n"
	const compile = "# x [x.test]\nx_test.go:3:4: cannot use 1 (untyped int constant) as string value in argument to f\nFAIL\tx [build failed]\nFAIL\n"
	const bare = "# x\nx.go:3:4: cannot use 1 (untyped int constant) as string value in argument to f\n"
	for _, tc := range []struct {
		name             string
		out              string
		exit             int
		killed           bool
		passed, failed   []string
		buildFailed, tmo bool
	}{
		{"pass", pass, 0, false, []string{"TestA", "TestB/sub", "TestB"}, []string{}, false, false},
		{"fail", fail, 1, false, []string{}, []string{"TestA"}, false, false},
		{"compile error", compile, 1, false, []string{}, []string{}, true, false},
		{"compile error without package line", bare, 1, false, []string{}, []string{}, true, false},
		{"vet", outVet, 1, false, []string{}, []string{}, true, false},
		{"setup", outSyntax, 1, false, []string{}, []string{}, true, false},
		{"timeout", outTimeout, 2, false, []string{}, []string{}, false, true},
		{"killed", "", -1, true, []string{}, []string{}, false, true},
		// Output that looks like a compile error is not one when the tests ran.
		{"tests ran", "=== RUN   TestA\nx.go:3:4: warning: odd\n--- FAIL: TestA (0.00s)\nFAIL\n", 1, false, []string{}, []string{"TestA"}, false, false},
	} {
		r := survivorRun{Exit: tc.exit}
		readSurvivorRun(&r, tc.out, tc.killed)
		if !reflect.DeepEqual(r.PassedTests, tc.passed) || !reflect.DeepEqual(r.FailedTests, tc.failed) || r.BuildFailed != tc.buildFailed || r.TimedOut != tc.tmo {
			t.Errorf("%s: %+v, want passed %v failed %v build %t timeout %t", tc.name, r, tc.passed, tc.failed, tc.buildFailed, tc.tmo)
		}
	}
}

func TestSurvivorJudge(t *testing.T) {
	ok := survivorRun{Exit: 0, PassedTests: []string{"TestA", "TestB"}}
	for _, tc := range []struct {
		name string
		orig survivorRun
		mut  survivorRun
		want bool
		part string
	}{
		{"original fails", survivorRun{Exit: 1, FailedTests: []string{"TestA"}}, survivorRun{Exit: 1, FailedTests: []string{"TestA"}}, false, "does not pass on the original"},
		{"original does not build", survivorRun{Exit: 1, BuildFailed: true}, survivorRun{Exit: 1}, false, "did not build"},
		{"nothing selected", survivorRun{Exit: 0}, survivorRun{Exit: 1, FailedTests: []string{"TestA"}}, false, "selected nothing"},
		{"original has failures", survivorRun{Exit: 0, PassedTests: []string{"TestA"}, FailedTests: []string{"TestB"}}, survivorRun{Exit: 1}, false, "failed on the original"},
		{"mutant passes", ok, survivorRun{Exit: 0, PassedTests: []string{"TestA", "TestB"}}, false, "does not detect the mutant"},
		{"mutant does not build", ok, survivorRun{Exit: 1, BuildFailed: true}, false, "did not build"},
		{"mutant times out", ok, survivorRun{Exit: 2, TimedOut: true}, false, "timed out"},
		{"mutant dies outside a test", ok, survivorRun{Exit: -1}, false, "no test that passes on the original"},
		{"other test fails", ok, survivorRun{Exit: 1, FailedTests: []string{"TestOther"}}, false, "no test that passes on the original"},
		{"demonstrated", ok, survivorRun{Exit: 1, PassedTests: []string{"TestB"}, FailedTests: []string{"TestA", "TestOther"}}, true, "fails on the mutant: TestA"},
	} {
		got, reason := judgeSurvivor(tc.orig, tc.mut)
		if got != tc.want || !strings.Contains(reason, tc.part) {
			t.Errorf("%s: judge = %t, %q; want %t mentioning %q", tc.name, got, reason, tc.want, tc.part)
		}
	}
}
