package gobuild

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testdataDir returns the absolute, symlink-free path of a testdata package.
func testdataDir(t *testing.T, name string) string {
	t.Helper()
	dir, err := realAbs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// runBinary runs the test binary in dir and reports whether it exited 0.
func runBinary(t *testing.T, binary, dir string) bool {
	t.Helper()
	cmd := exec.Command(binary, "-test.run", "^TestAnswer$")
	cmd.Dir = dir
	err := cmd.Run()
	if _, ok := err.(*exec.ExitError); err != nil && !ok {
		t.Fatalf("run %s: %v", binary, err)
	}
	return err == nil
}

func TestBinaryWithoutOverlay(t *testing.T) {
	dir := testdataDir(t, "pkg")
	tmp := t.TempDir()
	res, err := TestBinary(context.Background(), dir, nil, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "pkg.test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Binary == "" || len(res.Errors) != 0 {
		t.Fatalf("result = %+v, want a binary and no errors", res)
	}
	if !runBinary(t, res.Binary, dir) {
		t.Fatal("unmodified test binary fails")
	}
}

func TestOverlayReplacesAndAddsFiles(t *testing.T) {
	dir := testdataDir(t, "pkg")
	pkgFile := filepath.Join(dir, "pkg.go")
	addedFile := filepath.Join(dir, "zz_added.go")
	replaced := []byte("package pkg\n\nfunc Answer() int { return extraValue() }\n")

	for _, tc := range []struct {
		name  string
		value string
		pass  bool
	}{
		{"added file keeps the test green", "1", true},
		{"added file changes the behaviour", "2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			overlay := map[string][]byte{
				pkgFile:   replaced,
				addedFile: []byte("package pkg\n\nfunc extraValue() int { return " + tc.value + " }\n"),
			}
			res, err := TestBinary(context.Background(), dir, overlay, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "pkg.test"))
			if err != nil {
				t.Fatal(err)
			}
			if res.Binary == "" || len(res.Errors) != 0 {
				t.Fatalf("result = %+v, want a binary and no errors", res)
			}
			if got := runBinary(t, res.Binary, dir); got != tc.pass {
				t.Fatalf("test binary passes = %v, want %v", got, tc.pass)
			}
		})
	}
	if _, err := os.Stat(addedFile); err == nil {
		t.Fatal("overlay must not write into the package directory")
	}
}

// Compile errors are reported at the position inside the overlay source and
// under the overlay key, also when the package is reached through a symlink.
func TestCompileErrorPositions(t *testing.T) {
	realDir := testdataDir(t, "pkg")
	tmp := t.TempDir()
	linkDir := filepath.Join(tmp, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	pkgFile := filepath.Join(linkDir, "pkg.go")
	addedFile := filepath.Join(linkDir, "zz_added.go")

	var many strings.Builder
	many.WriteString("package pkg\n\nfunc broken() {\n")
	for range 12 {
		many.WriteString("\tvar _ int = \"s\"\n")
	}
	many.WriteString("}\n")

	overlay := map[string][]byte{
		pkgFile:   []byte("package pkg\n\nfunc Answer() int { return \"x\" }\n"),
		addedFile: []byte("package pkg\n\nfunc other() {\n\tundefinedName()\n}\n"),
	}
	res, err := TestBinary(context.Background(), linkDir, overlay, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "pkg.test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Binary != "" {
		t.Fatalf("Binary = %q, want empty on compile errors", res.Binary)
	}
	got := map[string]CompileError{}
	for _, e := range res.Errors {
		got[e.File] = e
	}
	if len(res.Errors) != 2 {
		t.Fatalf("errors = %+v, want exactly one per broken file", res.Errors)
	}
	if e := got[pkgFile]; e.Line != 3 || e.Col != 28 || !strings.Contains(e.Msg, `"x"`) {
		t.Errorf("error in replaced file = %+v, want line 3 col 28 about \"x\"", e)
	}
	if e := got[addedFile]; e.Line != 4 || e.Col != 2 || !strings.Contains(e.Msg, "undefinedName") {
		t.Errorf("error in added file = %+v, want line 4 col 2 about undefinedName", e)
	}

	// Past the compiler's error limit the "too many errors" line is not an error.
	overlay = map[string][]byte{addedFile: []byte(many.String())}
	res, err = TestBinary(context.Background(), linkDir, overlay, nil, filepath.Join(tmp, "work2"), filepath.Join(tmp, "pkg.test"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) == 0 {
		t.Fatal("no errors reported")
	}
	for _, e := range res.Errors {
		if e.File != addedFile || e.Msg == "too many errors" {
			t.Errorf("unexpected error %+v", e)
		}
	}
}

func TestPackageWithoutTestFiles(t *testing.T) {
	tmp := t.TempDir()
	out := filepath.Join(tmp, "notests.test")
	res, err := TestBinary(context.Background(), testdataDir(t, "notests"), nil, nil, filepath.Join(tmp, "work"), out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Binary != "" || len(res.Errors) != 0 {
		t.Fatalf("result = %+v, want empty", res)
	}
}

// A stale binary at the output path must not be reported for a package that
// writes none.
func TestStaleBinaryIsNotReported(t *testing.T) {
	tmp := t.TempDir()
	out := filepath.Join(tmp, "notests.test")
	if err := os.WriteFile(out, []byte("stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := TestBinary(context.Background(), testdataDir(t, "notests"), nil, nil, filepath.Join(tmp, "work"), out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Binary != "" {
		t.Fatalf("Binary = %q, want empty", res.Binary)
	}
}

func TestFailuresThatAreNotCompileErrors(t *testing.T) {
	tmp := t.TempDir()
	dir := testdataDir(t, "pkg")
	if _, err := TestBinary(context.Background(), filepath.Join(tmp, "missing"), nil, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "x.test")); err == nil {
		t.Error("missing package directory: want an error")
	}
	if _, err := TestBinary(context.Background(), dir, map[string][]byte{"relative.go": nil}, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "x.test")); err == nil {
		t.Error("relative overlay key: want an error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TestBinary(ctx, dir, nil, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "x.test")); err == nil {
		t.Error("cancelled context: want an error")
	}
}

func TestParseErrors(t *testing.T) {
	output := strings.Join([]string{
		"# example.com/p [example.com/p.test]",
		"./a.go:12:5: undefined: x",
		"../work/overlay-0.go:3:9: declared and not used: y",
		"\tcontinuation line a.go:1:1: not a diagnostic",
		"/abs/b.go:7:1: syntax error: unexpected }",
		"./a.go:13:1: too many errors",
		"FAIL\texample.com/p [build failed]",
	}, "\n")
	dir := "/mod/p"
	origin := map[string]string{"/mod/work/overlay-0.go": "/mod/p/c.go"}
	want := []CompileError{
		{File: "/mod/p/a.go", Line: 12, Col: 5, Msg: "undefined: x"},
		{File: "/mod/p/c.go", Line: 3, Col: 9, Msg: "declared and not used: y"},
		{File: "/abs/b.go", Line: 7, Col: 1, Msg: "syntax error: unexpected }"},
	}
	if got := parseErrors([]byte(output), dir, origin); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseErrors =\n%+v\nwant\n%+v", got, want)
	}
}

// Cancelling a build must stop everything the go command started, not only the
// go command itself (it starts the compiler and the linker). The go command is
// replaced by a script that leaves a `sleep` behind, which stands for them: a
// cancel that stops only the script leaves the sleeper alive.
func TestCancelStopsTheWholeBuild(t *testing.T) {
	sleeper := fmt.Sprintf("%d.%06d", 40000+os.Getpid()%10000, time.Now().UnixNano()%1000000)
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep " + sleeper + " &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	tmp := t.TempDir()
	began := time.Now()
	_, err := TestBinary(ctx, testdataDir(t, "pkg"), nil, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "pkg.test"))
	if err == nil || ctx.Err() == nil {
		t.Fatalf("err = %v, ctx.Err() = %v; want the cancelled build to fail with the context's error", err, ctx.Err())
	}
	if elapsed := time.Since(began); elapsed > 10*time.Second {
		t.Errorf("took %s after the cancel at 0.5s", elapsed)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		out, _ := exec.Command("pgrep", "-f", "sleep "+sleeper).Output()
		if strings.TrimSpace(string(out)) == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes of the cancelled build are still running (pids %s)", strings.Fields(string(out)))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The compiler stops after ten errors unless told otherwise; gcflags go to the
// package under test as one -gcflags.
func TestGcflagsLiftTheErrorLimit(t *testing.T) {
	dir := testdataDir(t, "pkg")
	var src strings.Builder
	src.WriteString("package pkg\n\nfunc Answer() int {\n")
	for i := range 14 {
		fmt.Fprintf(&src, "\t_ = undefined%d\n", i)
	}
	src.WriteString("\treturn 42\n}\n")
	overlay := map[string][]byte{filepath.Join(dir, "pkg.go"): []byte(src.String())}

	build := func(gcflags []string) []CompileError {
		t.Helper()
		tmp := t.TempDir()
		res, err := TestBinary(context.Background(), dir, overlay, gcflags, filepath.Join(tmp, "work"), filepath.Join(tmp, "pkg.test"))
		if err != nil {
			t.Fatal(err)
		}
		return res.Errors
	}
	if got := len(build(nil)); got != 10 {
		t.Errorf("without flags: %d errors, want the compiler's limit of 10", got)
	}
	if got := len(build([]string{"-e", "-lang=go1.21"})); got != 14 {
		t.Errorf("with -e and a second flag in the same -gcflags: %d errors, want all 14", got)
	}
}

// The go command can fail before anything is compiled (the module cannot be
// loaded): it exits with a failure and prints no diagnostic with a line and a
// column. That is an error of the build, not a list of compile errors.
func TestGoCommandFailureWithoutDiagnosticsIsAnError(t *testing.T) {
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const pkg = "package p\n\nfunc F() int { return 1 }\n"
	const test = "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {}\n"

	for _, tc := range []struct {
		name  string
		setup func(dir string)
	}{
		{"broken go.mod", func(dir string) {
			write(dir, "go.mod", "this is not a go.mod\n")
			write(dir, "p.go", pkg)
			write(dir, "p_test.go", test)
		}},
		{"no module at all", func(dir string) {
			write(dir, "p.go", pkg)
			write(dir, "p_test.go", test)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(dir)
			real, err := realAbs(dir)
			if err != nil {
				t.Fatal(err)
			}
			tmp := t.TempDir()
			res, err := TestBinary(context.Background(), real, nil, nil, filepath.Join(tmp, "work"), filepath.Join(tmp, "p.test"))
			if err == nil {
				t.Fatalf("err = nil, result %+v; want the go command's failure", res)
			}
			if !strings.Contains(err.Error(), "go test -c failed") {
				t.Errorf("err = %v, want it to say that go test -c failed and quote its output", err)
			}
			if len(res.Errors) != 0 || res.Binary != "" {
				t.Errorf("result = %+v, want no compile errors and no binary", res)
			}
		})
	}
}
