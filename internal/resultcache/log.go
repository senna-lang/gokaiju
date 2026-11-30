package resultcache

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Collector belongs to one package and observes every decision-relevant
// invocation, including failed solo/subset/confirmation attempts.
type Collector struct {
	Module    string
	Temporary string
	mu        sync.Mutex
	inputs    map[string]Input
	reason    string
	runs      int
}

func NewCollector(module, temporary string) *Collector {
	return &Collector{Module: module, Temporary: temporary, inputs: make(map[string]Input)}
}
func (c *Collector) Bypass(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason == "" {
		c.reason = reason
	}
}
func (c *Collector) Snapshot() ([]Input, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs == 0 && c.reason == "" {
		return nil, "no complete test executions"
	}
	return sortedInputs(c.inputs), c.reason
}

// Observe accepts only a complete log from an ordinary testing exit. Listing
// is intentionally handled by the caller without a log (testing returns before
// starting it). terminal is the framed package PASS/FAIL, not a test's output.
func (c *Collector) Observe(logPath, clone, dir string, env []string, active int, plain bool, exit int, terminal string, normal, clean bool) {
	if !normal || !clean || !((exit == 0 && terminal == "PASS") || (exit == 1 && terminal == "FAIL")) {
		c.Bypass("abnormal or incomplete test execution")
		return
	}
	f, err := os.Open(logPath)
	if err != nil {
		c.Bypass("missing input log")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() > MaxEntryBytes {
		c.Bypass("input log exceeds bound")
		return
	}
	inputs, err := parseLog(io.LimitReader(f, MaxEntryBytes+1), clone, dir, c.Module, c.Temporary, env, active, plain)
	if err != nil {
		c.Bypass(err.Error())
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runs++
	for _, in := range inputs {
		key := in.key()
		if old, ok := c.inputs[key]; ok && old.Digest != in.Digest {
			c.reason = "runtime input changed during execution"
		}
		c.inputs[key] = in
	}
	if len(c.inputs) > MaxInputs {
		c.reason = "too many runtime inputs"
	}
}

func parseLog(r io.Reader, clone, dir, module, temporary string, env []string, active int, plain bool) ([]Input, error) {
	reader := bufio.NewReaderSize(r, 16384)
	readLine := func() (string, error) { data, err := reader.ReadSlice('\n'); return string(data), err }
	line, err := readLine()
	if err != nil || line != "# test log\n" {
		return nil, errors.New("invalid input log header")
	}
	out := []Input{{Op: "getenv", Path: "GODEBUG", Digest: envDigest(env, "GODEBUG")}}
	loc := newLocations(clone, module, temporary)
	cwd, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, errors.New("unresolvable initial working directory")
	}
	for {
		line, err = readLine()
		if err == io.EOF && line == "" {
			return out, nil
		}
		if err != nil || len(line) > 16384 {
			return nil, errors.New("incomplete or oversized input log")
		}
		op, arg, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok || arg == "" || strings.ContainsAny(arg, "\x00\r\n") {
			return nil, errors.New("malformed input log")
		}
		var in Input
		switch op {
		case "getenv":
			if strings.Contains(arg, "=") {
				return nil, errors.New("malformed environment input")
			}
			switch arg {
			case "PWD", "GOTMPDIR", "GOKAIJU_COVER":
				return nil, errors.New("managed ephemeral environment input")
			}
			in = Input{Op: op, Path: arg, Digest: envDigest(env, arg)}
			if arg == "GOKAIJU_MUTANT" {
				in.Active, in.Plain = active, plain
			}
		case "open", "stat", "chdir":
			// Cleaning a path such as link/../file before the kernel follows
			// link changes its meaning. Such traversals are unprovable here.
			seenName := false
			for _, part := range strings.Split(arg, string(filepath.Separator)) {
				if part == ".." && seenName {
					return nil, errors.New("ambiguous runtime path traversal")
				}
				if part != "" && part != "." && part != ".." {
					seenName = true
				}
			}
			path := arg
			if !filepath.IsAbs(path) {
				path = filepath.Join(cwd, path)
			}
			path = filepath.Clean(path)
			in, err = observed(op, path, loc)
			if err != nil {
				return nil, err
			}
			if op == "chdir" {
				// A failed chdir cannot be reconstructed from a log without a
				// result field; do not guess the next working directory.
				fi, e := os.Stat(path)
				if e != nil || !fi.IsDir() {
					return nil, errors.New("unresolvable chdir")
				}
				cwd, e = filepath.EvalSymlinks(path)
				if e != nil {
					return nil, errors.New("unresolvable chdir")
				}
			}
		default:
			return nil, errors.New("unknown input log operation")
		}
		out = append(out, in)
		if len(out) > MaxInputs {
			return nil, errors.New("too many runtime inputs")
		}
	}
}
