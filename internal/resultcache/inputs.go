package resultcache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Input stores only the operation, logical name and digest. Active and Plain
// identify the fixed gokaiju environment role, not a user-provided value.
type Input struct {
	Op     string `json:"op"`
	Path   string `json:"path"`
	Digest string `json:"digest"`
	Active int    `json:"active,omitempty"`
	Plain  bool   `json:"plain,omitempty"`
}

func (in Input) key() string {
	return in.Op + "\x00" + in.Path + "\x00" + strconv.Itoa(in.Active) + "\x00" + strconv.FormatBool(in.Plain)
}
func within(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func envDigest(env []string, name string) string {
	value, set := "", false
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			value, set = v, true
		}
	}
	return Digest(struct {
		Set   bool
		Value string
	}{set, value})
}

// Match reobserves every input. environ must reproduce the actual child
// environment (not merely the parent environment).
func Match(inputs []Input, environ func(active int, plain bool) []string) bool {
	for _, in := range inputs {
		var d string
		var err error
		if in.Op == "getenv" {
			d = envDigest(environ(in.Active, in.Plain), in.Path)
		} else {
			d, err = pathDigest(in.Op, in.Path, func(s string) string { return s })
		}
		if err != nil || d != in.Digest {
			return false
		}
	}
	return true
}

// pathDigest includes link metadata along the entire path, target text and
// resolved destination; a symlinked parent is as relevant as a symlinked leaf.
// Directory metadata is strict too: copy-induced differences make the package
// ineligible rather than silently weakening the observed input identity.
func pathDigest(op, path string, logical func(string) string) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	put := func(v any) { _ = enc.Encode(v) }
	clean := filepath.Clean(path)
	var parts []string
	for p := clean; ; p = filepath.Dir(p) {
		parts = append(parts, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	for i := len(parts) - 1; i >= 0; i-- {
		// Ancestors of the managed clone are implementation scratch paths,
		// not ancestors of the logical source input.
		if logical(clean) != clean && logical(parts[i]) == parts[i] {
			continue
		}
		p := parts[i]
		info, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				put([]string{"missing", logical(p)})
				return hex.EncodeToString(h.Sum(nil)), nil
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return "", err
			}
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			put([]any{"link", logical(p), uint32(info.Mode()), info.Size(), info.ModTime().UnixNano(), target, logical(resolved)})
		}
	}
	info, err := os.Stat(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			put("missing target")
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		return "", err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return "", errors.New("special runtime input")
	}
	mtime, size := info.ModTime().UnixNano(), info.Size()
	put([]any{uint32(info.Mode()), size, mtime})
	if op == "open" && info.IsDir() {
		entries, err := os.ReadDir(clean)
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			fi, err := entry.Info()
			if err != nil {
				return "", err
			}
			mt, sz := fi.ModTime().UnixNano(), fi.Size()
			target, resolved := "", ""
			if fi.Mode()&os.ModeSymlink != 0 {
				child := filepath.Join(clean, entry.Name())
				target, err = os.Readlink(child)
				if err != nil {
					return "", err
				}
				resolved, err = pathDigest("stat", child, logical)
				if err != nil {
					return "", err
				}
			} else if !fi.Mode().IsRegular() && !fi.IsDir() {
				return "", errors.New("special directory input")
			}
			put([]any{entry.Name(), uint32(fi.Mode()), sz, mt, target, resolved})
		}
	} else if op == "open" && info.Mode().IsRegular() {
		f, err := os.Open(clean)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, f)
		closeErr := f.Close()
		if err != nil {
			return "", err
		}
		if closeErr != nil {
			return "", closeErr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sortedInputs(m map[string]Input) []Input {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]Input, 0, len(keys))
	for _, key := range keys {
		out = append(out, m[key])
	}
	return out
}

type locations struct {
	clone, realClone, module string
	temporary                []string
}

func newLocations(clone, module, temporary string) locations {
	realClone, _ := filepath.EvalSymlinks(clone)
	roots := []string{temporary, os.TempDir()}
	for _, root := range []string{temporary, os.TempDir()} {
		if real, err := filepath.EvalSymlinks(root); err == nil {
			roots = append(roots, real)
		}
	}
	return locations{clone: clone, realClone: realClone, module: module, temporary: roots}
}
func (l locations) logical(p string) string {
	for _, root := range []string{l.clone, l.realClone} {
		if within(root, p) {
			rel, _ := filepath.Rel(root, p)
			return filepath.Join(l.module, rel)
		}
	}
	return p
}
func (l locations) isClone(p string) bool { return within(l.clone, p) || within(l.realClone, p) }
func (l locations) isTemporary(p string) bool {
	for _, root := range l.temporary {
		if within(root, p) {
			return true
		}
	}
	return false
}

func observed(op, path string, loc locations) (Input, error) {
	mapped := loc.logical(path)
	if op == "open" {
		if _, e := os.Stat(path); errors.Is(e, os.ErrNotExist) {
			// The log records no syscall result: a missing read and a
			// generated file removed after a successful read are ambiguous.
			return Input{}, errors.New("unresolvable open input")
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Input{}, err
	}
	if !loc.isClone(path) && !within(loc.module, path) && loc.isTemporary(path) {
		return Input{}, errors.New("temporary runtime input")
	}
	if resolved != "" && !loc.isClone(resolved) && !within(loc.module, resolved) && loc.isTemporary(resolved) {
		return Input{}, errors.New("temporary symlink target")
	}
	d, err := pathDigest(op, path, loc.logical)
	if err != nil {
		return Input{}, err
	}
	original, err := pathDigest(op, mapped, func(p string) string { return p })
	if err != nil {
		return Input{}, err
	}
	if d != original {
		return Input{}, fmt.Errorf("sandbox input differs from original")
	}
	return Input{Op: op, Path: mapped, Digest: d}, nil
}
