package gitdiff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a git repository in a temporary directory, with a configuration of
// its own so that the user's does not change what the tests see.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// macOS reports the temporary directory through a symbolic link.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &repo{t: t, dir: dir}
	r.git("init", "-q", "-b", "main")
	r.git("config", "user.name", "test")
	r.git("config", "user.email", "test@example.com")
	return r
}

func (r *repo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// write puts lines, each followed by a newline, into the file.
func (r *repo) write(name string, lines ...string) {
	r.t.Helper()
	path := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) commit(msg string) {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
}

func (r *repo) changed(sub, ref string) *Lines {
	r.t.Helper()
	l, err := Changed(context.Background(), filepath.Join(r.dir, sub), ref)
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

// has lists which of the lines 1..n of file l reports as changed.
func has(l *Lines, file string, n int) []int {
	var out []int
	for i := 1; i <= n; i++ {
		if l.Has(file, i) {
			out = append(out, i)
		}
	}
	return out
}

func equal(a, b []int) bool {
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

func TestChangedLinesOfTheWorkingTree(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "one", "two", "three", "four", "five")
	r.write("same.go", "one", "two")
	r.write("gone.go", "one")
	r.commit("base")

	// Line 2 is modified, a line is removed after "three", and two lines are
	// added at the end. The numbers are those of the new file.
	r.write("a.go", "one", "TWO", "three", "five", "six", "seven")
	if err := os.Remove(filepath.Join(r.dir, "gone.go")); err != nil {
		t.Fatal(err)
	}

	l := r.changed("", "HEAD")
	if got, want := has(l, "a.go", 8), []int{2, 5, 6}; !equal(got, want) {
		t.Errorf("a.go: changed lines = %v, want %v", got, want)
	}
	if got := has(l, "same.go", 4); len(got) != 0 {
		t.Errorf("same.go: changed lines = %v, want none", got)
	}
	if got := has(l, "gone.go", 4); len(got) != 0 {
		t.Errorf("gone.go (deleted): changed lines = %v, want none", got)
	}
	if got := has(l, "never.go", 4); len(got) != 0 {
		t.Errorf("never.go (does not exist): changed lines = %v, want none", got)
	}
}

// What is staged and what is committed since the reference count as well as
// what is only in the working tree.
func TestStagedAndCommittedChangesCount(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "one", "two", "three")
	r.commit("base")
	r.git("tag", "base")

	r.write("a.go", "ONE", "two", "three")
	r.commit("first")
	r.write("a.go", "ONE", "TWO", "three")
	r.git("add", "-A")
	r.write("a.go", "ONE", "TWO", "THREE")

	if got, want := has(r.changed("", "base"), "a.go", 4), []int{1, 2, 3}; !equal(got, want) {
		t.Errorf("against base: changed lines = %v, want %v", got, want)
	}
	if got, want := has(r.changed("", "HEAD"), "a.go", 4), []int{2, 3}; !equal(got, want) {
		t.Errorf("against HEAD: changed lines = %v, want %v", got, want)
	}
}

// A file git does not know yet is new as a whole; an ignored one is not looked at.
func TestUntrackedFilesAreChangedAsAWhole(t *testing.T) {
	r := newRepo(t)
	r.write(".gitignore", "ignored.go")
	r.write("a.go", "one")
	r.commit("base")

	r.write("new.go", "one", "two", "three")
	r.write("sub/deep.go", "one")
	r.write("ignored.go", "one")

	l := r.changed("", "HEAD")
	if got, want := has(l, "new.go", 3), []int{1, 2, 3}; !equal(got, want) {
		t.Errorf("new.go: changed lines = %v, want %v", got, want)
	}
	if !l.Has("new.go", 100000) {
		t.Error("new.go: a line far down is not reported as changed")
	}
	if !l.Has("sub/deep.go", 1) {
		t.Error("sub/deep.go: not reported as changed")
	}
	if l.Has("ignored.go", 1) {
		t.Error("ignored.go is reported as changed")
	}
	if l.Has("a.go", 1) {
		t.Error("a.go is reported as changed")
	}
}

// The reference is compared from where the current branch left it: what the
// reference gained afterwards is not a change of this branch.
func TestChangesAreCountedFromTheMergeBase(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "one", "two", "three")
	r.write("b.go", "one", "two", "three")
	r.commit("base")

	r.git("checkout", "-q", "-b", "feature")
	r.write("a.go", "one", "TWO", "three")
	r.commit("feature work")

	r.git("checkout", "-q", "main")
	r.write("b.go", "ONE", "two", "three")
	r.commit("main moved on")
	r.git("checkout", "-q", "feature")

	l := r.changed("", "main")
	if got, want := has(l, "a.go", 4), []int{2}; !equal(got, want) {
		t.Errorf("a.go: changed lines = %v, want %v", got, want)
	}
	if got := has(l, "b.go", 4); len(got) != 0 {
		t.Errorf("b.go (changed on main only): changed lines = %v, want none", got)
	}
}

// File names are relative to the directory asked about, which may lie below
// the root of the repository; changes outside it are left out.
func TestNamesAreRelativeToTheDirectory(t *testing.T) {
	r := newRepo(t)
	r.write("top.go", "one")
	r.write("mod/a.go", "one", "two")
	r.write("mod/pkg/b.go", "one", "two")
	r.commit("base")

	r.write("top.go", "ONE")
	r.write("mod/a.go", "one", "TWO")
	r.write("mod/pkg/b.go", "ONE", "two")
	r.write("mod/pkg/new.go", "one")
	r.write("outside.go", "one")

	l := r.changed("mod", "HEAD")
	if got, want := has(l, "a.go", 3), []int{2}; !equal(got, want) {
		t.Errorf("a.go: changed lines = %v, want %v", got, want)
	}
	if got, want := has(l, "pkg/b.go", 3), []int{1}; !equal(got, want) {
		t.Errorf("pkg/b.go: changed lines = %v, want %v", got, want)
	}
	if !l.Has("pkg/new.go", 1) {
		t.Error("pkg/new.go (untracked): not reported as changed")
	}
	for _, name := range []string{"top.go", "../top.go", "mod/a.go", "outside.go", "../outside.go"} {
		if l.Has(name, 1) || l.Has(name, 2) {
			t.Errorf("%s is reported as changed", name)
		}
	}
}

// Added lines that look like the diff's own headers must not be read as such.
func TestAddedLinesThatLookLikeHeaders(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "one", "two", "three", "four")
	r.write("b.go", "one", "two")
	r.commit("base")

	r.write("a.go", "one", "++ b/b.go", "@@ -1,1 +1,2 @@", "-- a/b.go", "diff --git a/b.go b/b.go", "three", "four", "last")

	l := r.changed("", "HEAD")
	if got, want := has(l, "a.go", 10), []int{2, 3, 4, 5, 8}; !equal(got, want) {
		t.Errorf("a.go: changed lines = %v, want %v", got, want)
	}
	if got := has(l, "b.go", 4); len(got) != 0 {
		t.Errorf("b.go: changed lines = %v, want none", got)
	}
}

func TestFileNamesWithSpacesAndOtherScripts(t *testing.T) {
	r := newRepo(t)
	for _, name := range []string{"with space.go", "日本語.go", `quo"te.go`, "dir with space/a.go"} {
		r.write(name, "one", "two")
	}
	r.commit("base")
	for _, name := range []string{"with space.go", "日本語.go", `quo"te.go`, "dir with space/a.go"} {
		r.write(name, "one", "TWO")
	}

	l := r.changed("", "HEAD")
	for _, name := range []string{"with space.go", "日本語.go", `quo"te.go`, "dir with space/a.go"} {
		if got, want := has(l, name, 3), []int{2}; !equal(got, want) {
			t.Errorf("%s: changed lines = %v, want %v", name, got, want)
		}
	}
}

// A renamed file is changed only where its content is.
func TestRenamedFile(t *testing.T) {
	r := newRepo(t)
	r.write("old.go", "one", "two", "three", "four", "five", "six", "seven", "eight")
	r.commit("base")

	r.git("mv", "old.go", "new.go")
	r.write("new.go", "one", "two", "three", "FOUR", "five", "six", "seven", "eight")

	l := r.changed("", "HEAD")
	if got, want := has(l, "new.go", 9), []int{4}; !equal(got, want) {
		t.Errorf("new.go: changed lines = %v, want %v", got, want)
	}
}

func TestErrors(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "one")
	r.commit("base")

	// The error says what git said, not git's usage text.
	_, err := Changed(context.Background(), r.dir, "no-such-ref")
	if err == nil || !strings.Contains(err.Error(), "no-such-ref") || strings.Contains(err.Error(), "\n") {
		t.Errorf("unknown reference: err = %v, want one line that names it", err)
	}
	// A reference must not be read as an option of git.
	for _, ref := range []string{"", "--output=" + filepath.Join(r.dir, "written"), "-p"} {
		if _, err := Changed(context.Background(), r.dir, ref); err == nil {
			t.Errorf("reference %q gave no error", ref)
		}
	}
	if _, err := os.Stat(filepath.Join(r.dir, "written")); err == nil {
		t.Error("a reference that looks like an option made git write a file")
	}

	plain, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Above the temporary directory there must be no repository to find.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(plain))
	if _, err := Changed(context.Background(), plain, "HEAD"); err == nil {
		t.Error("a directory outside any repository gave no error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Changed(ctx, r.dir, "HEAD"); err == nil {
		t.Error("a cancelled context gave no error")
	}
}

func TestParseCountsHunkLines(t *testing.T) {
	// A hunk with context lines, as git writes without --unified=0, and a file
	// whose last line has no newline.
	out := strings.Join([]string{
		"diff --git a/a.go b/a.go",
		"index 1111111..2222222 100644",
		"--- a/a.go",
		"+++ b/a.go",
		"@@ -1,4 +1,5 @@ func header() {",
		" one",
		"-two",
		"+TWO",
		"+added",
		" three",
		" four",
		"@@ -10 +11 @@",
		"-ten",
		"\\ No newline at end of file",
		"+TEN",
		"\\ No newline at end of file",
		"diff --git a/gone.go b/gone.go",
		"deleted file mode 100644",
		"--- a/gone.go",
		"+++ /dev/null",
		"@@ -1,2 +0,0 @@",
		"-one",
		"-two",
		"diff --git a/bin b/bin",
		"Binary files a/bin and b/bin differ",
		"",
	}, "\n")
	l := &Lines{files: map[string]*fileLines{}}
	if err := l.parse([]byte(out)); err != nil {
		t.Fatal(err)
	}
	if got, want := has(l, "a.go", 12), []int{2, 3, 11}; !equal(got, want) {
		t.Errorf("a.go: changed lines = %v, want %v", got, want)
	}
	if got := has(l, "gone.go", 3); len(got) != 0 {
		t.Errorf("gone.go: changed lines = %v, want none", got)
	}
	if got := has(l, "/dev/null", 3); len(got) != 0 {
		t.Errorf("/dev/null: changed lines = %v, want none", got)
	}
}

func TestParseRejectsWhatItDoesNotUnderstand(t *testing.T) {
	for name, out := range map[string]string{
		"hunk before any file": "@@ -1 +1 @@\n-a\n+b\n",
		"broken hunk header":   "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +x @@\n-a\n+b\n",
		"hunk cut short":       "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n-a\n+b\n",
		// A hunk must have the lines its header announces and no others.
		"added line too many":       "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,1 @@\n+x\n+y\n-a\n-b\n",
		"removed line too many":     "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,2 @@\n-a\n-b\n+x\n+y\n",
		"context without old line":  "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,3 @@\n-a\n c\n+x\n+y\n",
		"context without new line":  "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,1 @@\n+x\n c\n-a\n-b\n",
		"something else in a hunk":  "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,1 @@\n-a\nwhat\n+b\n",
		"new name without a prefix": "diff --git a/a.go b/a.go\n--- a/a.go\n+++ a.go\n@@ -1 +1 @@\n-a\n+b\n",
	} {
		l := &Lines{files: map[string]*fileLines{}}
		if err := l.parse([]byte(out)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
