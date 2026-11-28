package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Outputs are taken from go1.25.7 `go test -count=1 -failfast`.
const (
	outTestFail = "--- FAIL: TestA (0.00s)\n    a_test.go:3: boom\nFAIL\nFAIL\texample.com/gt/fail\t0.321s\nFAIL\n"
	outPanic    = "--- FAIL: TestA (0.00s)\npanic: boom [recovered, repanicked]\n\ngoroutine 19 [running]:\ntesting.tRunner.func1.2({0x1048d8d20, 0x104909710})\nFAIL\texample.com/gt/panicp\t0.307s\nFAIL\n"
	outExit1    = "exit status 1\nFAIL\texample.com/gt/exitp\t0.226s\nFAIL\n"
	outFatal    = "2026/11/26 14:21:30 boom\nFAIL\texample.com/gt/fatal\t0.284s\nFAIL\n"
	outTimeout  = "panic: test timed out after 2s\n\trunning tests:\n\t\tTestA (2s)\n\ngoroutine 3 [running]:\nFAIL\texample.com/gt/timeoutp\t2.307s\nFAIL\n"
	outBuild    = "# example.com/gt/build [example.com/gt/build.test]\nbuild/b.go:2:16: declared and not used: y\nFAIL\texample.com/gt/build [build failed]\nFAIL\n"
	outVet      = "# example.com/gt/build\n# [example.com/gt/build]\nbuild/b.go:3:24: fmt.Printf format %d has arg \"s\" of wrong type string\nFAIL\texample.com/gt/build [build failed]\nFAIL\n"
	outSyntax   = "FAIL\texample.com/gt/build [setup failed]\nFAIL\n# example.com/gt/build\nbuild/a_test.go:3:35: expected operand, found '}'\n"

	// Not a verdict on the mutant: the tests never ran.
	outNoPackage   = "FAIL\t./nonexist [setup failed]\n# ./nonexist\nstat /tmp/gt/nonexist: directory not found\nFAIL\n"
	outNoGoFiles   = "FAIL\t. [setup failed]\n# .\nno Go files in /tmp/gt\n"
	outBadOverlay  = "go: reading overlay: open /nonexistent.json: no such file or directory\n"
	outToolchain   = "go: invalid GOTOOLCHAIN \"go9.9.9\"\n"
	outSignal      = "signal: killed\nFAIL\texample.com/gt/fail\t1.204s\nFAIL\n"
	outLinkFailure = "# example.com/gt/build.test\nld: symbol(s) not found\nFAIL\texample.com/gt/build [build failed]\nFAIL\n"
	outEmpty       = ""
)

// shimGo puts a fake `go` first on PATH that prints out and exits with code.
func shimGo(t *testing.T, out string, code int) {
	t.Helper()
	dir := t.TempDir()
	outFile := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(outFile, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncat '" + outFile + "'\nexit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestGoTestClassifiesOutput(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		code int
		want Outcome
	}{
		{"passing tests", "ok  \texample.com/gt/a\t0.2s\n", 0, outcomePass},
		{"no test files", "?   \texample.com/gt/a\t[no test files]\n", 0, outcomePass},
		{"failing test", outTestFail, 1, outcomeFail},
		{"panic", outPanic, 1, outcomeFail},
		{"os.Exit(1)", outExit1, 1, outcomeFail},
		{"log.Fatal", outFatal, 1, outcomeFail},
		{"time limit", outTimeout, 1, outcomeTimeout},
		{"compile error", outBuild, 1, outcomeBuild},
		{"vet error", outVet, 1, outcomeBuild},
		{"syntax error", outSyntax, 1, outcomeBuild},
	} {
		shimGo(t, tc.out, tc.code)
		got, err := newGoTest(2*time.Second)(t.TempDir(), ".", "")
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestGoTestRefusesToClassifyWithoutRunningTests(t *testing.T) {
	for _, tc := range []struct {
		name, out string
	}{
		{"missing package", outNoPackage},
		{"no Go files", outNoGoFiles},
		{"bad overlay", outBadOverlay},
		{"bad toolchain", outToolchain},
		{"signal: killed", outSignal},
		{"link failure", outLinkFailure},
		{"no output", outEmpty},
	} {
		shimGo(t, tc.out, 1)
		got, err := newGoTest(0)(t.TempDir(), ".", "")
		if err == nil {
			t.Errorf("%s: got outcome %q, want an error", tc.name, got)
			continue
		}
		if tc.out != "" && !strings.Contains(err.Error(), strings.Split(strings.TrimSpace(tc.out), "\n")[0]) {
			t.Errorf("%s: error %q lacks the go test output", tc.name, err)
		}
	}
}
