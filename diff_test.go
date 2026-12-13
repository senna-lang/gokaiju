package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// diffLineRepo is a committed module with one mutant and no uncommitted
// change, outside this repository, so --diff HEAD chooses nothing.
func diffLineRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/diffline\n\ngo 1.25.0\n")
	write("p.go", "package p\n\nfunc N(x int) int { return x + 1 }\n")
	write("p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestN(t *testing.T) {\n\tif N(1) != 2 {\n\t\tt.Fatal(N(1))\n\t}\n}\n")

	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CEILING_DIRECTORIES="+filepath.Dir(dir),
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.com")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	return dir
}

// The line that says how many mutants were chosen is written by run itself.
// The subprocess tests of --diff live in package e2e.
func TestDiffLineIsWrittenBeforeTheSummary(t *testing.T) {
	dir := diffLineRepo(t)
	for _, kv := range []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir),
	} {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--diff", "HEAD", dir}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit status %d\n%s", code, stderr.String())
	}
	lines := strings.Split(stdout.String(), "\n")
	if !strings.HasPrefix(lines[0], "diff HEAD: 0 of ") || !strings.HasSuffix(lines[0], " mutants") || strings.HasPrefix(lines[0], "diff HEAD: 0 of 0 ") {
		t.Errorf("first line = %q, want diff HEAD: 0 of <all> mutants", lines[0])
	}
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "Mutation testing completed") {
		t.Errorf("the summary does not follow the diff line:\n%s", stdout.String())
	}
}
