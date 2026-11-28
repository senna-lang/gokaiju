package pipeline

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// committedBasic copies ../../testdata/basic to a git repository of its own
// with one commit, and keeps git from reading the user's configuration or
// finding a repository above it.
func committedBasic(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, "basic")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "testdata", "basic"))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CEILING_DIRECTORIES", tmp)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.name", "test"},
		{"config", "user.email", "test@example.com"},
		{"add", "-A"},
		{"commit", "-q", "-m", "base"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	return dir
}

// With Diff only the mutants on changed lines are in the report, and Found
// still counts all of them.
func TestDiffKeepsOnlyTheMutantsOnChangedLines(t *testing.T) {
	dir := committedBasic(t)
	src := filepath.Join(dir, "basic.go")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	const sum = "func Sum(a, b int) int { return a + b }"
	if strings.Count(string(data), sum) != 1 {
		t.Fatalf("precondition: basic.go must have one %q", sum)
	}
	line := strings.Count(string(data[:strings.Index(string(data), sum)]), "\n") + 1
	changed := strings.Replace(string(data), sum, "func Sum(a, b int) int { return b + a }", 1)
	if err := os.WriteFile(src, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}

	all, err := Run(context.Background(), []string{dir}, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	out, err := Run(context.Background(), []string{dir}, Options{Workers: 2, Diff: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}

	got := statuses(out)
	if len(got) != 1 || got[line] != string(mutant.Killed) {
		t.Errorf("statuses = %v, want only line %d KILLED", got, line)
	}
	if out.Report.MutantsTotal != 1 {
		t.Errorf("report counts %d mutants, want 1", out.Report.MutantsTotal)
	}
	if total := len(statuses(all)); out.Found != all.Found || out.Found <= 1 || out.Found < total {
		t.Errorf("Found = %d with Diff and %d without (%d lines with mutants), want the same number of all mutants", out.Found, all.Found, total)
	}
	if out.EmbeddedBuilds != 1 || out.FallbackBuilds != 0 {
		t.Errorf("builds = %d embedded + %d fallback, want 1 + 0", out.EmbeddedBuilds, out.FallbackBuilds)
	}
}

func TestDiffWithoutChangesPreparesNoPackage(t *testing.T) {
	dir := committedBasic(t)
	out, err := Run(context.Background(), []string{dir}, Options{Workers: 2, Diff: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Report.Files) != 0 || out.EmbeddedBuilds != 0 || out.Found == 0 {
		t.Errorf("%d files in the report, %d embedded builds, %d mutants found; want 0, 0 and all mutants", len(out.Report.Files), out.EmbeddedBuilds, out.Found)
	}
}

func TestDiffAgainstAnUnknownReferenceIsAnError(t *testing.T) {
	dir := committedBasic(t)
	_, err := Run(context.Background(), []string{dir}, Options{Workers: 2, Diff: "no-such-ref"})
	if err == nil || !strings.Contains(err.Error(), "--diff no-such-ref") {
		t.Errorf("err = %v, want one that names --diff no-such-ref", err)
	}
}
