package schemata

// Test helpers: loading the shapes package, building test binaries with
// overlays through the real go tool, and running them.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

var (
	testdataMu    sync.Mutex
	testdataCache = map[string]*Package{}
)

// loadTestdata loads testdata/<name> once; every test analyses it afresh so
// that changing a Mode in one test does not leak into another.
func loadTestdata(t *testing.T, name string) *Plan {
	t.Helper()
	testdataMu.Lock()
	pkg := testdataCache[name]
	if pkg == nil {
		pkgs, err := Load(filepath.Join("testdata", name), []string{"."})
		if err == nil && len(pkgs) != 1 {
			err = fmt.Errorf("want 1 package, got %d", len(pkgs))
		}
		if err != nil {
			testdataMu.Unlock()
			t.Fatal(err)
		}
		pkg = pkgs[0]
		testdataCache[name] = pkg
	}
	testdataMu.Unlock()
	plan, err := Analyze(pkg)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func loadShapes(t *testing.T) *Plan { return loadTestdata(t, "shapes") }

// markers maps "// M:<name>" markers of the shapes source to line numbers.
func markers(t *testing.T, p *Plan) map[string]int {
	t.Helper()
	out := map[string]int{}
	re := regexp.MustCompile(`// M:(\w+)\s*$`)
	for i, line := range strings.Split(string(p.Pkg.files[0].src), "\n") {
		if m := re.FindStringSubmatch(line); m != nil {
			out[m[1]] = i + 1
		}
	}
	return out
}

func mutantsOnLine(p *Plan, line int) []*mutant.Mutant {
	var out []*mutant.Mutant
	for _, m := range p.Mutants {
		if m.Line == line {
			out = append(out, m)
		}
	}
	return out
}

func describe(m *mutant.Mutant) string {
	mode := map[mutant.Mode]string{mutant.Embedded: "E", mutant.Fallback: "F", mutant.Rejected: "R"}[m.Mode]
	return fmt.Sprintf("%s %s>%s %s", m.Type, m.Original, m.Replacement, mode)
}

// goTestC builds a test binary of dir with the overlay and returns the go
// tool's combined output; the error is non-nil when the build failed. gcflags
// are passed to the compiler through -gcflags.
func goTestC(dir string, overlay map[string][]byte, bin string, gcflags ...string) (string, error) {
	tmp, err := os.MkdirTemp("", "gokaiju-overlay")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	replace := map[string]string{}
	keyOf := map[string]string{}
	i := 0
	for path, content := range overlay {
		i++
		f := filepath.Join(tmp, strconv.Itoa(i)+".go")
		if err := os.WriteFile(f, content, 0o644); err != nil {
			return "", err
		}
		replace[path] = f
		keyOf[f] = path
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	ovFile := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(ovFile, data, 0o644); err != nil {
		return "", err
	}
	args := []string{"test", "-c", "-o", bin, "-vet=off", "-overlay=" + ovFile}
	if len(gcflags) > 0 {
		args = append(args, "-gcflags="+strings.Join(gcflags, " "))
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	// The go tool names overlay content by the file that holds it; map back to
	// the key so positions read as they would for the original path.
	text := string(out)
	for f, key := range keyOf {
		text = strings.ReplaceAll(text, f, key)
	}
	return text, err
}

var compileErrRe = regexp.MustCompile(`(?m)^(\S+\.go):(\d+):(\d+):`)

// buildSchemata builds the Schemata overlay of the plan the way the pipeline
// does: on a compile error it moves the innermost mutant at the error position
// to Fallback and retries. It returns the binary and the mutants it moved.
func buildSchemata(t *testing.T, p *Plan, bin string) (moved []*mutant.Mutant) {
	t.Helper()
	for range 100 {
		overlay, err := p.Schemata()
		if err != nil {
			t.Fatal(err)
		}
		out, err := goTestC(p.Pkg.Dir, overlay, bin, p.CompilerFlags()...)
		if err == nil {
			return moved
		}
		locs := compileErrRe.FindAllStringSubmatch(out, -1)
		if len(locs) == 0 {
			t.Fatalf("build failed without a position:\n%s", out)
		}
		var hit []*mutant.Mutant
		for _, loc := range locs {
			line, _ := strconv.Atoi(loc[2])
			col, _ := strconv.Atoi(loc[3])
			file := loc[1]
			if !filepath.IsAbs(file) {
				file = filepath.Join(p.Pkg.Dir, file)
			}
			if hit = p.Locate(file, line, col); hit != nil {
				break
			}
		}
		if hit == nil {
			t.Fatalf("compile error outside every embedded mutant:\n%s", out)
		}
		hit[0].Mode = mutant.Fallback
		moved = append(moved, hit[0])
	}
	t.Fatal("too many rebuilds")
	return nil
}

// run executes a test binary in dir and returns its stdout.
func run(t *testing.T, bin, dir string, args []string, env ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %v (%v): %v\n%s%s", bin, args, env, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func dump(t *testing.T, bin, dir string, env ...string) string {
	return run(t, bin, dir, []string{"-test.run", "^TestDump$"}, env...)
}

// writeModule writes files into a fresh temporary module and returns its
// directory. t.TempDir lies below a symlink on macOS, which is what the
// overlay keys have to survive.
func writeModule(t *testing.T, goVersion string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/tmpmod\n\ngo " + goVersion + "\n"
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func loadOne(t *testing.T, dir string) *Plan {
	t.Helper()
	pkgs, err := Load(dir, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("want 1 package, got %d", len(pkgs))
	}
	plan, err := Analyze(pkgs[0])
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

// cleanEnv is the environment without the gokaiju variables: a fixture binary
// must only see the ones a test passes, also when these tests themselves run
// under gokaiju.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, mutant.EnvActive+"=") || strings.HasPrefix(kv, mutant.EnvCover+"=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}
