//go:build darwin || linux

// Package gobuild builds the test binary of one package with a set of source
// files replaced through `go test -overlay`, and turns the compiler's
// diagnostics into data.
//
// Responsibilities:
//   - write the overlay contents to disk and the overlay JSON that `go`
//     expects;
//   - run `go test -c` in the package directory, in a process group of its own
//     that is killed as a whole when the context is cancelled;
//   - report compile errors as positions (absolute file, line, column) so the
//     caller can map them back to a mutant. The go command prints the path of
//     the replacement file, not the path of the file it replaced; positions
//     are translated back to the overlay key the caller used;
//   - report a package without test files as an empty Binary, not an error.
package gobuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/senna-lang/gokaiju/internal/procgroup"
)

// CompileError is one diagnostic of the form "file:line:col: message".
type CompileError struct {
	// File is an absolute path. For a replaced or added file it is the
	// overlay key the caller passed in.
	File      string
	Line, Col int
	Msg       string
}

// Result is the outcome of TestBinary.
type Result struct {
	// Binary is the path of the test binary. It is "" when the package has no
	// test files or when compilation failed.
	Binary string
	// Errors are the compile errors. When there are any, Binary is "".
	Errors []CompileError
}

// buildGroupGoneLimit is how long to wait for the processes of a build to be
// gone after the go command has ended.
const buildGroupGoneLimit = time.Second

// maxBuildOutputInError bounds how much of the go command's output is quoted
// in an error that is not a compile error.
const maxBuildOutputInError = 4000

// diagnostic matches "path:line:col: message". Continuation lines of a
// diagnostic start with whitespace and "# pkg" headers start with '#', so
// neither matches.
var diagnostic = regexp.MustCompile(`^([^\s#].*?):(\d+):(\d+): (.*)$`)

// TestBinary runs `go test -c -o <out> -vet=off -ldflags=-w -overlay=<json>`
// in pkgDir. The contents of overlay, keyed by absolute path of the file to
// replace or add, are written below workDir. gcflags, if not empty, are
// compiler flags for the package under test: they are passed as one
// -gcflags=<flags separated by spaces> (a second -gcflags would replace the
// first, so everything goes in one).
//
// Compile errors are returned in Result.Errors. Any other failure (the go
// command cannot start, the module cannot be loaded, ...) is returned as an
// error. A package without test files yields Result{} and no error.
func TestBinary(ctx context.Context, pkgDir string, overlay map[string][]byte, gcflags []string, workDir, out string) (Result, error) {
	dir, err := realAbs(pkgDir)
	if err != nil {
		return Result{}, fmt.Errorf("resolve package dir: %w", err)
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return Result{}, fmt.Errorf("resolve output path: %w", err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create work dir: %w", err)
	}
	work, err := realAbs(workDir)
	if err != nil {
		return Result{}, fmt.Errorf("resolve work dir: %w", err)
	}

	overlayJSON, origin, err := writeOverlay(overlay, work)
	if err != nil {
		return Result{}, err
	}

	// A stale binary must never be mistaken for the result of this build.
	if err := os.Remove(out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, fmt.Errorf("remove stale binary: %w", err)
	}

	args := []string{"test", "-c", "-o", out, "-vet=off", "-ldflags=-w", "-overlay=" + overlayJSON}
	if len(gcflags) > 0 {
		args = append(args, "-gcflags="+strings.Join(gcflags, " "))
	}
	cmd := exec.CommandContext(ctx, "go", args...)
	// The go command starts the compiler and the linker; cancelling must stop
	// them too.
	procgroup.Configure(cmd, nil)
	// Dir is the symlink-free path: the go command computes relative paths in
	// its diagnostics and matches overlay keys against its working directory.
	cmd.Dir = dir
	output, runErr := cmd.CombinedOutput()
	if cmd.Process != nil {
		// The compiler and the linker may outlive a killed go command for a
		// moment, still writing to its working directory.
		procgroup.KillAndWait(cmd.Process, buildGroupGoneLimit)
	}
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil // go exited with status 0; a descendant held the pipe
	}
	if runErr != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return Result{}, fmt.Errorf("run go test -c: %w", runErr)
		}
		if errs := parseErrors(output, dir, origin); len(errs) > 0 {
			return Result{Errors: errs}, nil
		}
		return Result{}, fmt.Errorf("go test -c failed (%v): %s", runErr, tail(output))
	}

	if _, err := os.Stat(out); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// `go test -c` succeeds without writing a binary when the
			// package has no test files.
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("stat test binary: %w", err)
	}
	return Result{Binary: out}, nil
}

// realAbs returns the absolute, symlink-free form of path.
func realAbs(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// writeOverlay writes every replacement into work and the overlay JSON next
// to them. It returns the JSON path and a map from each replacement file back
// to the key the caller used.
func writeOverlay(overlay map[string][]byte, work string) (jsonPath string, origin map[string]string, err error) {
	keys := make([]string, 0, len(overlay))
	for k := range overlay {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	replace := make(map[string]string, len(keys))
	origin = make(map[string]string, len(keys))
	for i, key := range keys {
		if !filepath.IsAbs(key) {
			return "", nil, fmt.Errorf("overlay key %q is not an absolute path", key)
		}
		// Resolve symlinks of the directory so the key equals the path the
		// go command sees. The file itself may not exist (an added file).
		dir, err := filepath.EvalSymlinks(filepath.Dir(key))
		if err != nil {
			return "", nil, fmt.Errorf("resolve overlay key %q: %w", key, err)
		}
		repl := filepath.Join(work, fmt.Sprintf("overlay-%d.go", i))
		if err := os.WriteFile(repl, overlay[key], 0o644); err != nil {
			return "", nil, fmt.Errorf("write overlay file: %w", err)
		}
		replace[filepath.Join(dir, filepath.Base(key))] = repl
		origin[repl] = key
	}

	data, err := json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		return "", nil, fmt.Errorf("encode overlay: %w", err)
	}
	jsonPath = filepath.Join(work, "overlay.json")
	if err := os.WriteFile(jsonPath, data, 0o644); err != nil {
		return "", nil, fmt.Errorf("write overlay json: %w", err)
	}
	return jsonPath, origin, nil
}

// parseErrors extracts diagnostics from the go command's output. Relative
// paths are relative to dir. Paths of replacement files are translated to the
// overlay key.
func parseErrors(output []byte, dir string, origin map[string]string) []CompileError {
	var errs []CompileError
	for _, line := range bytes.Split(output, []byte("\n")) {
		m := diagnostic.FindSubmatch(bytes.TrimSuffix(line, []byte("\r")))
		if m == nil {
			continue
		}
		msg := string(m[4])
		if msg == "too many errors" {
			continue
		}
		lineNo, err1 := strconv.Atoi(string(m[2]))
		col, err2 := strconv.Atoi(string(m[3]))
		if err1 != nil || err2 != nil {
			continue
		}
		file := string(m[1])
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		file = filepath.Clean(file)
		if key, ok := origin[file]; ok {
			file = key
		}
		errs = append(errs, CompileError{File: file, Line: lineNo, Col: col, Msg: msg})
	}
	return errs
}

// tail returns the last maxBuildOutputInError bytes of b.
func tail(b []byte) string {
	if len(b) > maxBuildOutputInError {
		b = b[len(b)-maxBuildOutputInError:]
	}
	return string(b)
}
