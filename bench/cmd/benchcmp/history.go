package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// historyVersion is the only history and evidence file format this tool reads.
const historyVersion = 1

// suiteFlags are the go test flags every mutant run passes before its package.
// A positive timeout adds -timeout in whole seconds. The flags are part of the
// context identity, so a different time limit starts a fresh history.
func suiteFlags(timeout time.Duration) []string {
	flags := []string{"-count=1", "-failfast"}
	if timeout > 0 {
		flags = append(flags, fmt.Sprintf("-timeout=%ds", int(timeout/time.Second)))
	}
	return flags
}

// goEnvKeys are the go env variables that select the toolchain and build
// configuration. GOMAXPROCS is read from the process environment instead.
var goEnvKeys = []string{"GOVERSION", "GOOS", "GOARCH", "GOFLAGS", "GOEXPERIMENT", "CGO_ENABLED"}

// historyContext identifies the inputs a recorded outcome depends on. Outcomes
// are shared only between runs whose contexts serialize identically. It does not
// capture time, background load, or machine state.
type historyContext struct {
	Revision string            `json:"revision"`
	Content  string            `json:"content"`
	Package  string            `json:"package"`
	Env      map[string]string `json:"env"`
	Suite    []string          `json:"suite"`
}

// id is the sha256 of the context's JSON form. Map keys marshal sorted, so the
// same context always yields the same id.
func (c historyContext) id() string {
	data, err := json.Marshal(c)
	if err != nil {
		// The fields are strings, string maps, and string slices; Marshal cannot fail.
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// currentContext describes the module at dir as it is now. Mutated runs are
// limited to timeout, zero for none, and the limit is part of the identity.
func currentContext(dir, pkg string, timeout time.Duration) (historyContext, error) {
	root, err := resolvePath(dir)
	if err != nil {
		return historyContext{}, err
	}
	content, err := treeDigest(root)
	if err != nil {
		return historyContext{}, fmt.Errorf("hashing %s: %w", root, err)
	}
	env, err := goEnv(root)
	if err != nil {
		return historyContext{}, err
	}
	return historyContext{
		Revision: gitRevision(root),
		Content:  content,
		Package:  pkg,
		Env:      env,
		Suite:    suiteFlags(timeout),
	}, nil
}

// gitRevision is the HEAD commit of the repository containing dir. It returns
// "" when dir is not in a repository with a commit; the content digest still
// covers the working tree.
func gitRevision(dir string) string {
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// goEnv reports the toolchain settings that govern go test in dir. The go
// command runs with the inherited environment, so GOTOOLCHAIN and similar
// variables take effect as they would for the mutant runs.
func goEnv(dir string) (map[string]string, error) {
	cmd := exec.Command("go", append([]string{"env", "-json"}, goEnvKeys...)...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var all map[string]string
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	env := make(map[string]string, len(goEnvKeys)+1)
	for _, k := range goEnvKeys {
		v, ok := all[k]
		if !ok {
			return nil, fmt.Errorf("go env: no value for %s", k)
		}
		env[k] = v
	}
	env["GOMAXPROCS"] = os.Getenv("GOMAXPROCS")
	return env, nil
}

// treeDigest hashes the name, permissions, and content of every entry under
// root, except .git. Symbolic links are recorded as their targets and never
// followed. root must already be symlink-free.
func treeDigest(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "link %q %q\n", name, target)
		case mode.IsDir():
			fmt.Fprintf(h, "dir %q %o\n", name, mode.Perm())
		case mode.IsRegular():
			sum, err := fileDigest(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "file %q %o %s\n", name, mode.Perm(), sum)
		default:
			return fmt.Errorf("%s: unsupported file type %s", name, mode.Type())
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fileDigest streams the file at p through sha256.
func fileDigest(p string) (string, error) {
	f, err := os.Open(p)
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

// resolvePath returns the absolute form of p with symlinks resolved, so one file
// has one spelling (macOS reports /var as /private/var).
func resolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// resolveFile is resolvePath for a file that may not exist yet: it resolves the
// directory and keeps the base name.
func resolveFile(file string) (string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}

// checkHistoryPath rejects a history or evidence file inside moduleDir. The
// context hashes every file in moduleDir, so such a file would change the digest
// on the next run and never match its own history.
func checkHistoryPath(moduleDir, file string) error {
	mod, err := resolvePath(moduleDir)
	if err != nil {
		return err
	}
	f, err := resolveFile(file)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(mod, f)
	if err != nil {
		return err
	}
	outside := rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
	if !outside {
		return fmt.Errorf("%s is inside %s, whose contents the history hashes; place it outside the module", file, moduleDir)
	}
	return nil
}

// historyStore is the history file opened for one context. It keeps every
// bucket in the file, so saving never drops other contexts.
type historyStore struct {
	path    string
	ctx     historyContext
	id      string
	buckets map[string]*historyBucket
}

// historyBucket holds the outcomes recorded for one context.
type historyBucket struct {
	context historyContext
	mutants map[key]outcomeSet
}

// outcomeSet is a set of outcomes. A set keeps repeated observations from
// counting twice.
type outcomeSet map[Outcome]bool

// historyFile is the on-disk history format.
type historyFile struct {
	Version int          `json:"version"`
	Buckets []bucketFile `json:"buckets"`
}

type bucketFile struct {
	ID      string         `json:"id"`
	Context historyContext `json:"context"`
	Mutants []observation  `json:"mutants"`
}

// observation is one mutant's outcome set at one site. The history file and the
// evidence file share this shape.
type observation struct {
	File     string    `json:"file"`
	Line     int       `json:"line"`
	Column   int       `json:"column"`
	Type     string    `json:"type"`
	Outcomes []Outcome `json:"outcomes"`
}

// evidenceFile is the input to history-import. Its context must be the output
// of history-context for the module as it now stands.
type evidenceFile struct {
	Version      int            `json:"version"`
	Context      historyContext `json:"context"`
	Observations []observation  `json:"observations"`
}

// openHistory binds the history file to the context of dir, pkg, and the time
// limit of the mutated runs, zero for none, then loads it. A missing file is an
// empty history.
func openHistory(file, dir, pkg string, timeout time.Duration) (*historyStore, error) {
	if err := checkHistoryPath(dir, file); err != nil {
		return nil, err
	}
	ctx, err := currentContext(dir, pkg, timeout)
	if err != nil {
		return nil, err
	}
	s := &historyStore{
		path:    file,
		ctx:     ctx,
		id:      ctx.id(),
		buckets: map[string]*historyBucket{},
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.load(data); err != nil {
		return nil, fmt.Errorf("history %s: %w", file, err)
	}
	return s, nil
}

// load parses data as a history file, rejecting any malformed or inconsistent
// content before the store is used.
func (s *historyStore) load(data []byte) error {
	var f historyFile
	if err := decodeStrict(data, &f); err != nil {
		return err
	}
	if f.Version != historyVersion {
		return fmt.Errorf("version %d, want %d", f.Version, historyVersion)
	}
	for _, b := range f.Buckets {
		if b.ID != b.Context.id() {
			return fmt.Errorf("bucket %s: id does not match its context", b.ID)
		}
		if _, dup := s.buckets[b.ID]; dup {
			return fmt.Errorf("bucket %s appears twice", b.ID)
		}
		bucket := &historyBucket{context: b.Context, mutants: map[key]outcomeSet{}}
		for _, o := range b.Mutants {
			k, err := observationKey(o)
			if err != nil {
				return fmt.Errorf("bucket %s: %w", b.ID, err)
			}
			if _, dup := bucket.mutants[k]; dup {
				return fmt.Errorf("bucket %s: %s appears twice", b.ID, k)
			}
			outs := outcomeSet{}
			for _, out := range o.Outcomes {
				outs[out] = true
			}
			bucket.mutants[k] = outs
		}
		s.buckets[b.ID] = bucket
	}
	return nil
}

// observe returns the outcomes recorded earlier for k in this context, then
// records runs. A nil store observes nothing, so callers without -history need
// no branch.
func (s *historyStore) observe(k key, runs []Outcome) []Outcome {
	if s == nil {
		return nil
	}
	prior := s.recalled(k)
	s.record(k, runs)
	return prior
}

// recalled returns the outcomes recorded for k in this context, in canonical
// order.
func (s *historyStore) recalled(k key) []Outcome {
	b := s.buckets[s.id]
	if b == nil {
		return nil
	}
	return canonicalOutcomes(b.mutants[k])
}

// record adds outcomes to the set for k in this context.
func (s *historyStore) record(k key, outcomes []Outcome) {
	if len(outcomes) == 0 {
		return
	}
	b := s.buckets[s.id]
	if b == nil {
		b = &historyBucket{context: s.ctx, mutants: map[key]outcomeSet{}}
		s.buckets[s.id] = b
	}
	outs := b.mutants[k]
	if outs == nil {
		outs = outcomeSet{}
		b.mutants[k] = outs
	}
	for _, o := range outcomes {
		outs[o] = true
	}
}

// mutantCount is the number of mutants recorded for this context.
func (s *historyStore) mutantCount() int {
	if b := s.buckets[s.id]; b != nil {
		return len(b.mutants)
	}
	return 0
}

// save writes the store atomically. Output is sorted, so saving an unchanged
// store reproduces the file byte for byte.
func (s *historyStore) save() error {
	if s == nil {
		return nil
	}
	ids := make([]string, 0, len(s.buckets))
	for id := range s.buckets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	f := historyFile{Version: historyVersion, Buckets: []bucketFile{}}
	for _, id := range ids {
		b := s.buckets[id]
		keys := make([]key, 0, len(b.mutants))
		for k := range b.mutants {
			keys = append(keys, k)
		}
		sortKeys(keys)
		bf := bucketFile{ID: id, Context: b.context, Mutants: []observation{}}
		for _, k := range keys {
			bf.Mutants = append(bf.Mutants, observation{
				File:     k.File,
				Line:     k.Line,
				Column:   k.Column,
				Type:     k.Type,
				Outcomes: canonicalOutcomes(b.mutants[k]),
			})
		}
		f.Buckets = append(f.Buckets, bf)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, append(data, '\n'))
}

// writeFileAtomic replaces file with data through a temporary file in the same
// directory, so a failed write leaves the previous file intact.
func writeFileAtomic(file string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// canonicalOutcomes lists the members of set in PASS, FAIL, BUILD, TIMEOUT order.
func canonicalOutcomes(set outcomeSet) []Outcome {
	var out []Outcome
	for _, o := range []Outcome{outcomePass, outcomeFail, outcomeBuild, outcomeTimeout} {
		if set[o] {
			out = append(out, o)
		}
	}
	return out
}

// validOutcome reports whether o is one of the four outcomes a mutant run can
// produce.
func validOutcome(o Outcome) bool {
	switch o {
	case outcomePass, outcomeFail, outcomeBuild, outcomeTimeout:
		return true
	}
	return false
}

// validModuleFile reports whether name is a clean, module-relative, slash-separated
// path that stays inside the module.
func validModuleFile(name string) bool {
	return name != "" && !strings.HasPrefix(name, "/") && path.Clean(name) == name &&
		filepath.IsLocal(filepath.FromSlash(name))
}

// observationKey checks the shape of one observation and returns its mutation key.
// It does not read any source file; the import checks the site separately.
func observationKey(o observation) (key, error) {
	if !validModuleFile(o.File) {
		return key{}, fmt.Errorf("file %q is not a module-relative path", o.File)
	}
	if o.Line < 1 || o.Column < 1 {
		return key{}, fmt.Errorf("%s:%d:%d: line and column must be at least 1", o.File, o.Line, o.Column)
	}
	if _, ok := replacements[o.Type]; !ok {
		return key{}, fmt.Errorf("%s:%d:%d: unknown mutation type %q", o.File, o.Line, o.Column, o.Type)
	}
	if len(o.Outcomes) == 0 {
		return key{}, fmt.Errorf("%s: no outcomes", key{o.File, o.Line, o.Column, o.Type})
	}
	seen := make(map[Outcome]bool, len(o.Outcomes))
	for _, out := range o.Outcomes {
		if !validOutcome(out) {
			return key{}, fmt.Errorf("%s: unknown outcome %q", key{o.File, o.Line, o.Column, o.Type}, out)
		}
		if seen[out] {
			return key{}, fmt.Errorf("%s: outcome %s listed twice", key{o.File, o.Line, o.Column, o.Type}, out)
		}
		seen[out] = true
	}
	return key{o.File, o.Line, o.Column, o.Type}, nil
}

// decodeStrict decodes exactly one JSON value, rejecting unknown fields and any
// trailing data.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

// flagValues parses "-name value" pairs for a history command. Every name must be
// in allowed and may appear once.
func flagValues(cmd string, args []string, allowed ...string) (map[string]string, error) {
	vals := map[string]string{}
	for i := 0; i < len(args); i++ {
		name, ok := strings.CutPrefix(args[i], "-")
		if !ok || !slices.Contains(allowed, name) {
			return nil, fmt.Errorf("%s: unknown flag %q", cmd, args[i])
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("%s: %s needs a value", cmd, args[i])
		}
		if _, dup := vals[name]; dup {
			return nil, fmt.Errorf("%s: -%s given twice", cmd, name)
		}
		vals[name] = args[i+1]
		i++
	}
	return vals, nil
}

// requireFlags reports the first name in names missing from vals.
func requireFlags(cmd string, vals map[string]string, names ...string) error {
	for _, n := range names {
		if vals[n] == "" {
			return fmt.Errorf("%s: -%s is required", cmd, n)
		}
	}
	return nil
}

// runHistoryContext prints the context identity of the module at -dir, for use
// as the context of an evidence file.
func runHistoryContext(args []string, stdout, stderr io.Writer) int {
	vals, err := flagValues("history-context", args, "dir", "pkg")
	if err == nil {
		err = requireFlags("history-context", vals, "dir", "pkg")
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	ctx, err := currentContext(vals["dir"], vals["pkg"], 0)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	data, err := json.MarshalIndent(ctx, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fmt.Fprintf(stdout, "%s\n", data)
	return 0
}

// runHistoryImport merges externally measured observations into -history. Nothing
// is written unless every observation is valid and the evidence context matches
// the module as it now stands.
func runHistoryImport(args []string, stdout, stderr io.Writer) int {
	vals, err := flagValues("history-import", args, "dir", "pkg", "history", "evidence")
	if err == nil {
		err = requireFlags("history-import", vals, "dir", "pkg", "history", "evidence")
	}
	if err == nil {
		err = checkHistoryPath(vals["dir"], vals["evidence"])
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	store, err := openHistory(vals["history"], vals["dir"], vals["pkg"], 0)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	n, err := importEvidence(store, vals["dir"], vals["evidence"])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := store.save(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fmt.Fprintf(stdout, "history_observations: %d\nhistory_mutants: %d\n", n, store.mutantCount())
	return 0
}

// importEvidence checks every observation in file against the module at dir and
// records the valid ones in store. It returns how many were recorded. A failure
// leaves store unchanged.
func importEvidence(store *historyStore, dir, file string) (int, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	var ev evidenceFile
	if err := decodeStrict(data, &ev); err != nil {
		return 0, fmt.Errorf("evidence %s: %w", file, err)
	}
	if ev.Version != historyVersion {
		return 0, fmt.Errorf("evidence %s: version %d, want %d", file, ev.Version, historyVersion)
	}
	if ev.Context.id() != store.id {
		return 0, fmt.Errorf("evidence %s: measured in a different context than the module now at %s (source, revision, toolchain, or package differs); rerun history-context", file, dir)
	}
	root, err := resolvePath(dir)
	if err != nil {
		return 0, err
	}
	type entry struct {
		key  key
		outs []Outcome
	}
	seen := map[key]bool{}
	entries := make([]entry, 0, len(ev.Observations))
	for _, o := range ev.Observations {
		k, err := observationKey(o)
		if err != nil {
			return 0, fmt.Errorf("evidence %s: %w", file, err)
		}
		if seen[k] {
			return 0, fmt.Errorf("evidence %s: %s appears twice", file, k)
		}
		seen[k] = true
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(o.File)))
		if err != nil {
			return 0, fmt.Errorf("evidence %s: %s: %w", file, k, err)
		}
		if _, err := mutate(o.File, src, o.Line, o.Column, o.Type); err != nil {
			return 0, fmt.Errorf("evidence %s: %s does not name a mutation site: %w", file, k, err)
		}
		entries = append(entries, entry{key: k, outs: o.Outcomes})
	}
	for _, e := range entries {
		store.record(e.key, e.outs)
	}
	return len(entries), nil
}
