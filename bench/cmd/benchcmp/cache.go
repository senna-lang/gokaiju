package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Cache comparisons intentionally do not use compareSets: every identity and
// every status matters here, including TIMED OUT, with no arbitration or aliases.
type cacheIdentity struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Type   string `json:"type"`
}

type cacheDifference struct {
	Identity cacheIdentity `json:"identity"`
	Ref      string        `json:"ref"`
	Other    string        `json:"other"`
}

type cacheComparison struct {
	Ref          string            `json:"ref"`
	Other        string            `json:"other"`
	RefExit      int               `json:"ref_exit"`
	OtherExit    int               `json:"other_exit"`
	ExitEqual    bool              `json:"exit_equal"`
	RefModule    string            `json:"ref_module"`
	OtherModule  string            `json:"other_module"`
	RefMutants   int               `json:"ref_mutants"`
	OtherMutants int               `json:"other_mutants"`
	Differences  []cacheDifference `json:"differences"`
	Errors       []string          `json:"errors"`
	Equal        bool              `json:"equal"`
}

func loadCacheReport(name string) (string, map[cacheIdentity]string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	var rep jsonReport
	dec := json.NewDecoder(f)
	if err := dec.Decode(&rep); err != nil {
		return "", nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return "", nil, fmt.Errorf("report must contain exactly one JSON object")
	}
	if rep.GoModule == "" || rep.Files == nil {
		return "", nil, fmt.Errorf("report lacks go_module or files array")
	}
	set := make(map[cacheIdentity]string)
	for _, file := range rep.Files {
		for _, m := range file.Mutations {
			id := cacheIdentity{file.FileName, m.Line, m.Column, m.Type}
			if id.File == "" || id.Line < 1 || id.Column < 1 || id.Type == "" {
				return "", nil, fmt.Errorf("invalid mutant identity: %+v", id)
			}
			switch m.Status {
			case "KILLED", "LIVED", "NOT COVERED", "NOT VIABLE", "TIMED OUT":
			default:
				return "", nil, fmt.Errorf("unknown status %q for %+v", m.Status, id)
			}
			if _, exists := set[id]; exists {
				return "", nil, fmt.Errorf("duplicate mutant identity: %+v", id)
			}
			set[id] = m.Status
		}
	}
	return rep.GoModule, set, nil
}

func compareCacheReports(ref, other string, refExit, otherExit int) cacheComparison {
	c := cacheComparison{
		Ref: ref, Other: other, RefExit: refExit, OtherExit: otherExit,
		ExitEqual: refExit == otherExit, Differences: []cacheDifference{}, Errors: []string{},
	}
	rm, rs, re := loadCacheReport(ref)
	om, os, oe := loadCacheReport(other)
	c.RefModule, c.OtherModule = rm, om
	c.RefMutants, c.OtherMutants = len(rs), len(os)
	if re != nil {
		c.Errors = append(c.Errors, "ref: "+re.Error())
	}
	if oe != nil {
		c.Errors = append(c.Errors, "other: "+oe.Error())
	}
	if re == nil && oe == nil {
		for id, status := range rs {
			if actual := os[id]; actual != status {
				c.Differences = append(c.Differences, cacheDifference{id, status, actual})
			}
		}
		for id, status := range os {
			if _, exists := rs[id]; !exists {
				c.Differences = append(c.Differences, cacheDifference{id, "", status})
			}
		}
	}
	sort.Slice(c.Differences, func(i, j int) bool {
		a, b := c.Differences[i].Identity, c.Differences[j].Identity
		return lessKey(key{a.File, a.Line, a.Column, a.Type}, key{b.File, b.Line, b.Column, b.Type})
	})
	c.Equal = len(c.Errors) == 0 && c.ExitEqual && rm == om && len(c.Differences) == 0
	return c
}

func runCacheCompare(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("benchcmp cache-compare", flag.ContinueOnError)
	flags.SetOutput(stderr)
	ref := flags.String("ref", "", "uncached report")
	other := flags.String("other", "", "cached report")
	refExit := flags.Int("ref-exit", -1, "uncached process exit code")
	otherExit := flags.Int("other-exit", -1, "cached process exit code")
	if flags.Parse(args) != nil {
		return 2
	}
	if flags.NArg() != 0 || *ref == "" || *other == "" || *refExit < 0 || *otherExit < 0 {
		fmt.Fprintln(stderr, "cache-compare: need -ref, -other, -ref-exit and -other-exit")
		return 2
	}
	c := compareCacheReports(*ref, *other, *refExit, *otherExit)
	if err := writeCacheJSON(stdout, c); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if len(c.Errors) != 0 {
		return 2
	}
	if !c.Equal {
		return 1
	}
	return 0
}

type cacheStateFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Mode   string `json:"mode"`
	SHA256 string `json:"sha256"`
}

type cacheState struct {
	Root    string           `json:"root"`
	Exists  bool             `json:"exists"`
	Entries int              `json:"entries"`
	Files   []cacheStateFile `json:"files"`
}

func fileSHA256(name string) (string, error) {
	f, err := os.Open(name)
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

func inspectCache(root string) (cacheState, error) {
	state := cacheState{Root: root, Files: []cacheStateFile{}}
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if !info.IsDir() {
		return state, fmt.Errorf("cache root is not a directory: %s", root)
	}
	state.Exists = true
	err = filepath.WalkDir(root, func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("nonregular cache file: %s", name)
		}
		digest, err := fileSHA256(name)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		state.Files = append(state.Files, cacheStateFile{rel, info.Size(), info.Mode().String(), digest})
		parts := strings.Split(rel, "/")
		if len(parts) == 3 && parts[0] == "results-v1" && strings.HasSuffix(parts[2], ".json") {
			state.Entries++
		}
		return nil
	})
	return state, err
}

func runCacheState(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("benchcmp cache-state", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "cache root to inventory without modifying it")
	if flags.Parse(args) != nil {
		return 2
	}
	if flags.NArg() != 0 || *dir == "" {
		fmt.Fprintln(stderr, "cache-state: need -dir")
		return 2
	}
	state, err := inspectCache(*dir)
	if err == nil {
		err = writeCacheJSON(stdout, state)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

func writeCacheJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}
