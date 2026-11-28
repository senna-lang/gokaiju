//go:build darwin || linux

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func take(t *testing.T, dir string) Snapshot {
	t.Helper()
	s, err := Take(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSnapshotOfAnUntouchedTreeIsEqual(t *testing.T) {
	dir := module(t)
	a, b := take(t, dir), take(t, dir)
	if diff := a.Diff(b); len(diff) != 0 {
		t.Errorf("Diff = %v, want none", diff)
	}
	if !a.Equal(b) {
		t.Error("Equal = false for two snapshots of an untouched tree")
	}
}

func TestSnapshotListsEntriesWithoutFollowingLinks(t *testing.T) {
	dir := module(t)
	s := take(t, dir)
	for _, rel := range []string{".", "go.mod", "sub", "sub/a.go", "link.go"} {
		if _, ok := s[rel]; !ok {
			t.Errorf("no entry for %q in %v", rel, s)
		}
	}
	if got := s["link.go"].Target; got != "sub/a.go" {
		t.Errorf("link target = %q, want the link's own text sub/a.go", got)
	}
}

// Every kind of change a test can leave behind is a difference.
func TestSnapshotDetectsChanges(t *testing.T) {
	later := time.Now().Add(time.Hour)
	tests := []struct {
		name   string
		change func(t *testing.T, dir string)
		want   string // the path the difference names
	}{
		{"file added", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "sub", "new.txt"), "x")
		}, "sub/new.txt"},
		{"file removed", func(t *testing.T, dir string) {
			must(t, os.Remove(filepath.Join(dir, "sub", "a.go")))
		}, "sub/a.go"},
		{"content changed with another size", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "sub", "a.go"), "package sub // longer\n")
		}, "sub/a.go"},
		{"same size, only the modification time differs", func(t *testing.T, dir string) {
			must(t, os.Chtimes(filepath.Join(dir, "sub", "a.go"), later, later))
		}, "sub/a.go"},
		{"mode changed", func(t *testing.T, dir string) {
			must(t, os.Chmod(filepath.Join(dir, "sub", "a.go"), 0o600))
		}, "sub/a.go"},
		{"directory added", func(t *testing.T, dir string) {
			must(t, os.Mkdir(filepath.Join(dir, "out"), 0o755))
		}, "out"},
		{"directory removed", func(t *testing.T, dir string) {
			must(t, os.RemoveAll(filepath.Join(dir, "sub")))
		}, "sub"},
		{"directory mode changed", func(t *testing.T, dir string) {
			must(t, os.Chmod(filepath.Join(dir, "sub"), 0o700))
		}, "sub"},
		{"symbolic link re-pointed", func(t *testing.T, dir string) {
			must(t, os.Remove(filepath.Join(dir, "link.go")))
			must(t, os.Symlink("go.mod", filepath.Join(dir, "link.go")))
		}, "link.go"},
		{"file replaced by a directory", func(t *testing.T, dir string) {
			must(t, os.Remove(filepath.Join(dir, "sub", "a.go")))
			must(t, os.Mkdir(filepath.Join(dir, "sub", "a.go"), 0o755))
		}, "sub/a.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := module(t)
			before := take(t, dir)
			tt.change(t, dir)
			after := take(t, dir)
			if before.Equal(after) {
				t.Fatal("Equal = true after the change")
			}
			diff := before.Diff(after)
			if !strings.Contains(strings.Join(diff, "\n"), tt.want) {
				t.Errorf("Diff = %v, want it to name %s", diff, tt.want)
			}
		})
	}
}

func TestTakeFailsOnAMissingDirectory(t *testing.T) {
	if _, err := Take(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("Take of a missing directory succeeded")
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), 0o644))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A directory's modification time changes whenever an entry is made or removed
// in it, also when the entry is gone again: it says nothing about what is left.
func TestSnapshotIgnoresDirectoryTimesSoMakingAndRemovingIsNoChange(t *testing.T) {
	dir := module(t)
	before := take(t, dir)

	write(t, filepath.Join(dir, "sub", "tmp.txt"), "x")
	must(t, os.Remove(filepath.Join(dir, "sub", "tmp.txt")))
	later := time.Now().Add(time.Hour)
	must(t, os.Chtimes(filepath.Join(dir, "sub"), later, later))
	must(t, os.Chtimes(dir, later, later))

	if diff := before.Diff(take(t, dir)); len(diff) != 0 {
		t.Errorf("Diff = %v, want none: only directory times changed", diff)
	}
}

// The repository's own metadata at the module root is neither listed nor
// compared: git rewrites it for reasons of its own (an index refresh).
func TestSnapshotIgnoresTheGitDirectoryAtTheRoot(t *testing.T) {
	dir := module(t)
	s := take(t, dir)
	for path := range s {
		if path == ".git" || strings.HasPrefix(path, ".git/") {
			t.Errorf("snapshot lists %s", path)
		}
	}
	before := s
	write(t, filepath.Join(dir, ".git", "index"), "refreshed")
	must(t, os.Remove(filepath.Join(dir, ".git", "HEAD")))
	if diff := before.Diff(take(t, dir)); len(diff) != 0 {
		t.Errorf("Diff = %v, want none: only .git changed", diff)
	}
}

// Only the one at the root: a .git below it is part of the module's content.
func TestSnapshotListsNestedGitDirectories(t *testing.T) {
	dir := module(t)
	write(t, filepath.Join(dir, "sub", ".git"), "gitdir: elsewhere")
	if _, ok := take(t, dir)["sub/.git"]; !ok {
		t.Error("sub/.git is not listed")
	}
}
