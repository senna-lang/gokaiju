// Package resultcache implements opt-in, complete-package result reuse.
package resultcache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

const Schema = 1
const Adapter = "go1.25-testlog-v1"
const MaxEntryBytes = 16 << 20
const MaxInputs = 100000
const MaxMutants = 100000

var ErrInsideModule = errors.New("--cache-dir must be outside the target module")

// Identity describes the current build and final ordered mutation plan.
// Fixed is a digest: it never contains environment values or source contents.
type Identity struct {
	Root    string     `json:"root"`
	Module  string     `json:"module"`
	Package string     `json:"package"`
	Fixed   string     `json:"fixed"`
	Plan    []Mutation `json:"plan"`
}

type Mutation struct {
	File        string      `json:"file"`
	ID          int         `json:"id"`
	Line        int         `json:"line"`
	Column      int         `json:"column"`
	Type        mutant.Type `json:"type"`
	Original    string      `json:"original"`
	Replacement string      `json:"replacement"`
	Mode        mutant.Mode `json:"mode"`
	Probe       int         `json:"probe"`
}

func Plan(root string, ms []*mutant.Mutant) []Mutation {
	out := make([]Mutation, 0, len(ms))
	for _, m := range ms {
		rel, _ := filepath.Rel(root, m.File)
		out = append(out, Mutation{filepath.ToSlash(rel), m.ID, m.Line, m.Column, m.Type, m.Original, m.Replacement, m.Mode, m.Probe})
	}
	return out
}

type Entry struct {
	Schema   int             `json:"schema"`
	Adapter  string          `json:"adapter"`
	Identity Identity        `json:"identity"`
	Inputs   []Input         `json:"inputs"`
	Statuses []mutant.Status `json:"statuses"`
}

type Store struct{ Root string }

func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func Digest(v any) string    { b, _ := json.Marshal(v); return digest(b) }

// FileDigest streams the file rather than allocating its full contents.
func FileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s Store) path(id Identity) string {
	return filepath.Join(s.Root, "results-v1", Digest([]string{id.Root, id.Module}), Digest(id.Package)+".json")
}

// ResolveRoot resolves existing symlink ancestors, including a not-yet-created
// cache directory. Nothing is created while validating the location.
func ResolveRoot(root, module string) (string, error) {
	if root == "" {
		d, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(d, "gokaiju")
	}
	// Resolve components before applying "..": cleaning link/../cache first
	// would validate a different directory from the one the caller specified.
	abs := string(filepath.Separator)
	if !filepath.IsAbs(root) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		abs, err = filepath.EvalSymlinks(cwd)
		if err != nil {
			return "", err
		}
	}
	for _, part := range strings.Split(root, string(filepath.Separator)) {
		switch part {
		case "", ".":
			continue
		case "..":
			abs = filepath.Dir(abs)
			continue
		}
		abs = filepath.Join(abs, part)
		resolved, err := filepath.EvalSymlinks(abs)
		if err == nil {
			abs = resolved
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if info, statErr := os.Lstat(abs); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", err
		}
	}
	mod, err := filepath.EvalSymlinks(module)
	if err != nil {
		return "", err
	}
	if within(mod, abs) {
		return "", ErrInsideModule
	}
	return abs, nil
}

func validDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}
func valid(e *Entry) bool {
	id := e.Identity
	if e.Schema != Schema || e.Adapter != Adapter || !filepath.IsAbs(id.Root) || id.Module == "" || id.Package == "" || !validDigest(id.Fixed) || len(id.Plan) == 0 || len(id.Plan) > MaxMutants || len(e.Statuses) != len(id.Plan) || len(e.Inputs) == 0 || len(e.Inputs) > MaxInputs {
		return false
	}
	seen := make(map[int]bool, len(id.Plan))
	for i, m := range id.Plan {
		if m.ID <= 0 || seen[m.ID] || m.File == "" || filepath.IsAbs(m.File) || m.File == ".." || strings.HasPrefix(m.File, "../") || m.Line < 1 || m.Column < 1 || m.Type == "" || m.Original == "" || m.Replacement == "" || m.Mode < mutant.Embedded || m.Mode > mutant.Rejected {
			return false
		}
		seen[m.ID] = true
		switch e.Statuses[i] {
		case mutant.Killed, mutant.Lived, mutant.NotCovered, mutant.NotViable:
		default:
			return false
		}
		if m.Mode == mutant.Rejected && e.Statuses[i] != mutant.NotViable {
			return false
		}
	}
	keys := make(map[string]bool, len(e.Inputs))
	for _, in := range e.Inputs {
		key := in.key()
		if keys[key] || !validDigest(in.Digest) || len(in.Path) > 16384 || in.Path == "" {
			return false
		}
		keys[key] = true
		switch in.Op {
		case "getenv":
			if strings.ContainsAny(in.Path, "=\x00\r\n") || in.Active < 0 || (in.Plain && in.Active != 0) {
				return false
			}
			if in.Path == mutant.EnvActive {
				if in.Active != 0 && !seen[in.Active] {
					return false
				}
			} else if in.Active != 0 || in.Plain {
				return false
			}
			switch in.Path {
			case "PWD", "GOTMPDIR", mutant.EnvCover:
				return false
			}
		case "open", "stat", "chdir":
			if !filepath.IsAbs(in.Path) || in.Active != 0 || in.Plain {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Load treats invalid, truncated and foreign entries as misses. Only storage
// errors are returned; callers can warn once without changing test verdicts.
func (s Store) Load(id Identity) (*Entry, string, error) {
	f, err := os.Open(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "no entry", nil
	}
	if err != nil {
		return nil, "storage unavailable", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, "storage unavailable", err
	}
	if info.Size() > MaxEntryBytes {
		return nil, "invalid entry", nil
	}
	dec := json.NewDecoder(io.LimitReader(f, MaxEntryBytes+1))
	dec.DisallowUnknownFields()
	var e Entry
	if dec.Decode(&e) != nil || !valid(&e) {
		return nil, "invalid entry", nil
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return nil, "invalid entry", nil
	}
	if !reflect.DeepEqual(e.Identity, id) {
		return nil, "build or mutation inputs changed", nil
	}
	return &e, "", nil
}

// Save publishes a single complete entry with a same-directory atomic rename.
func (s Store) Save(e *Entry) error {
	if !valid(e) {
		return errors.New("invalid cache candidate")
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if len(data) > MaxEntryBytes {
		return errors.New("cache entry exceeds size bound")
	}
	path := s.path(e.Identity)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Tighten directories even when another invocation created them first.
	for _, d := range []string{s.Root, filepath.Join(s.Root, "results-v1"), dir} {
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, ".entry-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
