//go:build darwin || linux

package sandbox

// Responsibilities of this file: recording what a copy of the module looks like
// and telling whether it still looks that way.
//
// A run that leaves something behind (a crash skips the test's cleanup; a test
// may also keep a file on purpose, a cache or a golden file, even when it
// passes) spoils the copy for the next run: the next test can fail on the
// leftover without any mutant, or pass because of it. But throwing every copy
// away after every run would copy the module again and again, and most runs
// leave nothing. A Snapshot lists every entry of the tree as the copy was made,
// not following symbolic links: path relative to the root, kind and mode and,
// for a file, size and modification time, for a link its target text. After a
// run the tree is listed again: the same list means the copy is as good as
// new, any added, removed or changed entry means it is not.
//
// Directory modification times are not part of the list: they change whenever
// an entry is made or removed, also when it is gone again, and a test that
// makes a temporary file and removes it leaves nothing. A directory counts by
// its existence and mode. The module's .git directory is neither listed nor
// compared: git refreshes its index and other files for reasons of its own, no
// test is judged by them, and listing it costs the most in a large repository.
// The comparison is otherwise strict: a harmless difference costs one new
// copy, a missed one a wrong verdict.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// Entry is what a Snapshot records about one path.
type Entry struct {
	// Mode holds the file type and permission bits.
	Mode fs.FileMode
	// Size is the size of a file or link; 0 for a directory, whose size is
	// the file system's business.
	Size int64
	// ModTime is the modification time in nanoseconds since the epoch; 0 for
	// a directory (see above).
	ModTime int64
	// Target is the text of a symbolic link, "" otherwise.
	Target string
}

// Snapshot maps the slash-separated path relative to the root ("." for the
// root itself) to its Entry.
type Snapshot map[string]Entry

// Take lists the tree below dir, without following symbolic links and without
// the .git entry at the root.
func Take(dir string) (Snapshot, error) {
	s := make(Snapshot)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info() // an Lstat: a link is described, not followed
		if err != nil {
			return err
		}
		e := Entry{Mode: info.Mode(), Size: info.Size(), ModTime: info.ModTime().UnixNano()}
		switch {
		case info.IsDir():
			e.Size, e.ModTime = 0, 0
		case info.Mode()&fs.ModeSymlink != 0:
			if e.Target, err = os.Readlink(path); err != nil {
				return err
			}
		}
		s[filepath.ToSlash(rel)] = e
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("sandbox: list %s: %w", dir, err)
	}
	return s, nil
}

// Equal reports whether the two snapshots list the same entries.
func (s Snapshot) Equal(o Snapshot) bool {
	if len(s) != len(o) {
		return false
	}
	for path, e := range s {
		if oe, ok := o[path]; !ok || oe != e {
			return false
		}
	}
	return true
}

// Diff describes how o differs from s, one line per path, sorted. It is empty
// exactly when Equal is true.
func (s Snapshot) Diff(o Snapshot) []string {
	var out []string
	for path, e := range s {
		oe, ok := o[path]
		switch {
		case !ok:
			out = append(out, path+": removed")
		case oe != e:
			out = append(out, path+": changed")
		}
	}
	for path := range o {
		if _, ok := s[path]; !ok {
			out = append(out, path+": added")
		}
	}
	sort.Strings(out)
	return out
}
