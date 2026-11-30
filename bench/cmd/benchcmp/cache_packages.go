package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const cacheFixtureModule = "example.com/gokaiju-cache-packages"

var errCachePackageComparison = errors.New("cache package comparison or reuse assertions failed")

type cacheCommandRecord struct {
	Dir      string   `json:"dir"`
	Args     []string `json:"args"`
	Started  string   `json:"started"`
	Finished string   `json:"finished"`
	Seconds  float64  `json:"seconds"`
	Exit     int      `json:"exit"`
	Log      string   `json:"log"`
	Error    string   `json:"error,omitempty"`
}

type cachePackageAssertion struct {
	Scenario string            `json:"scenario"`
	Expected map[string]string `json:"expected"`
	Observed map[string]string `json:"observed"`
	Pass     bool              `json:"pass"`
}

// cache-packages owns a fresh output directory. It never writes in the source
// repository, nor reuses a caller's cache, fixture, or older benchmark evidence.
func runCachePackages(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("benchcmp cache-packages", flag.ContinueOnError)
	flags.SetOutput(stderr)
	binary := flags.String("gokaiju", "", "gokaiju binary to use unchanged for every run")
	out := flags.String("out", "", "new dedicated work directory; must not exist")
	workers := flags.Int("workers", 2, "same worker policy for every run")
	if flags.Parse(args) != nil {
		return 2
	}
	if flags.NArg() != 0 || *binary == "" || *out == "" || *workers < 1 {
		fmt.Fprintln(stderr, "cache-packages: need -gokaiju, -out and positive -workers")
		return 2
	}
	if err := cachePackages(*binary, *out, *workers, stdout); err != nil {
		fmt.Fprintln(stderr, "cache-packages:", err)
		if errors.Is(err, errCachePackageComparison) {
			return 1
		}
		return 2
	}
	return 0
}

func cachePackages(binary, out string, workers int, stdout io.Writer) error {
	binary, err := filepath.Abs(binary)
	if err != nil {
		return err
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return err
	}
	binaryDigest, err := fileSHA256(binary)
	if err != nil {
		return err
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return err
	}
	if err := os.Mkdir(out, 0o700); err != nil {
		return fmt.Errorf("create fresh -out (existing evidence is never replaced): %w", err)
	}
	fixture := filepath.Join(out, "fixture")
	live := filepath.Join(out, "cache-live")
	seed := filepath.Join(out, "cache-seed")
	for _, dir := range []string{fixture, filepath.Join(fixture, "a"), filepath.Join(fixture, "b"), live} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	clean := map[string]string{
		"go.mod": "module " + cacheFixtureModule + "\n\ngo 1.25.0\n",
		"a/a.go": "package a\n\nfunc Positive(x int) bool { return x > 0 }\n",
		"b/b.go": "package b\n\nfunc Positive(x int) bool { return x > 0 }\n",
	}
	for _, pkg := range []string{"a", "b"} {
		clean[pkg+"/"+pkg+"_test.go"] = "package " + pkg + "\n\nimport \"testing\"\n\nfunc TestPositive(t *testing.T) {\n\tif !Positive(1) || Positive(0) || Positive(-1) {\n\t\tt.Fatal(\"Positive boundary\")\n\t}\n}\n"
	}
	for name, contents := range clean {
		if err := os.WriteFile(filepath.Join(fixture, name), []byte(contents), 0o600); err != nil {
			return err
		}
	}
	edited := "package a\n\nfunc Positive(x int) bool { return 0 < x }\n"
	if err := saveCacheEvidence(filepath.Join(out, "sources.json"), map[string]any{
		"clean": clean, "edit": map[string]string{"a/a.go": edited},
	}); err != nil {
		return err
	}
	// As in compare.sh, preserve the effective caller flags and append count=1.
	goEnv := exec.Command("go", "env", "GOFLAGS")
	goEnv.Dir = fixture
	callerFlags, err := goEnv.Output()
	if err != nil {
		return fmt.Errorf("read effective GOFLAGS: %w", err)
	}
	goflags := strings.TrimSpace(string(callerFlags))
	if goflags != "" {
		goflags += " "
	}
	goflags += "-count=1"
	env := cacheBenchmarkEnv("GOFLAGS", goflags, os.Environ())
	toolchain := os.Getenv("GOTOOLCHAIN")
	if toolchain == "" {
		toolchain = "go1.25.7"
	}
	env = cacheBenchmarkEnv("GOTOOLCHAIN", toolchain, env)
	if err := saveCacheEvidence(filepath.Join(out, "env.json"), map[string]any{
		"gokaiju": binary, "gokaiju_sha256": binaryDigest, "workers": workers,
		"caller_GOFLAGS": strings.TrimSpace(string(callerFlags)), "GOFLAGS": goflags,
		"GOTOOLCHAIN": toolchain, "fixture": fixture, "cache_live": live, "cache_seed": seed,
		"command_timeout_seconds": 300,
	}); err != nil {
		return err
	}
	if _, err := executeCacheCommand(out, "go-version", fixture, env, []string{"go", "version"}); err != nil {
		return err
	}
	if err := saveCacheState(filepath.Join(out, "cache-before.json"), live); err != nil {
		return err
	}
	commands := map[string]cacheCommandRecord{}
	invoke := func(name string, cached bool) error {
		argv := []string{binary, "--workers", fmt.Sprint(workers), "-o", filepath.Join(out, name+".json")}
		if cached {
			argv = append(argv, "--cache", "--cache-dir", live)
		}
		argv = append(argv, "./a", "./b")
		record, err := executeCacheCommand(out, name, fixture, env, argv)
		if err != nil {
			return err
		}
		commands[name] = record
		if cached {
			return saveCacheState(filepath.Join(out, name+"-state.json"), live)
		}
		return nil
	}
	if err := invoke("clean-uncached", false); err != nil {
		return err
	}
	if err := invoke("clean-cache-first", true); err != nil {
		return err
	}
	if err := copyCacheTree(live, seed); err != nil {
		return err
	}
	if err := saveCacheState(filepath.Join(out, "cache-seed-state.json"), seed); err != nil {
		return err
	}
	restore := func(name string) error {
		if err := os.RemoveAll(live); err != nil {
			return err
		}
		if err := copyCacheTree(seed, live); err != nil {
			return err
		}
		return saveCacheState(filepath.Join(out, name+"-before-state.json"), live)
	}
	if err := restore("nochange-cache"); err != nil {
		return err
	}
	if err := invoke("nochange-cache", true); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(fixture, "a", "a.go"), []byte(edited), 0o600); err != nil {
		return err
	}
	if err := invoke("edit-uncached", false); err != nil {
		return err
	}
	if err := restore("edit-cache"); err != nil {
		return err
	}
	if err := invoke("edit-cache", true); err != nil {
		return err
	}
	comparisons := make([]cacheComparison, 0, 3)
	for _, pair := range [][2]string{
		{"clean-uncached", "clean-cache-first"},
		{"clean-uncached", "nochange-cache"},
		{"edit-uncached", "edit-cache"},
	} {
		c := compareCacheReports(filepath.Join(out, pair[0]+".json"), filepath.Join(out, pair[1]+".json"), commands[pair[0]].Exit, commands[pair[1]].Exit)
		comparisons = append(comparisons, c)
		if err := saveCacheEvidence(filepath.Join(out, pair[1]+"-comparison.json"), c); err != nil {
			return err
		}
	}
	assertions := make([]cachePackageAssertion, 0, 2)
	for _, scenario := range []string{"nochange-cache", "edit-cache"} {
		observed, err := cachePackageOutcomes(commands[scenario].Log)
		if err != nil {
			return err
		}
		expected := map[string]string{cacheFixtureModule + "/a": "hit", cacheFixtureModule + "/b": "hit"}
		if scenario == "edit-cache" {
			expected[cacheFixtureModule+"/a"] = "miss"
		}
		a := cachePackageAssertion{Scenario: scenario, Expected: expected, Observed: observed, Pass: len(observed) == len(expected)}
		for pkg, status := range expected {
			a.Pass = a.Pass && observed[pkg] == status
		}
		assertions = append(assertions, a)
	}
	passed := true
	for _, c := range comparisons {
		passed = passed && c.Equal
	}
	for _, c := range commands {
		passed = passed && c.Exit == 0
	}
	for _, a := range assertions {
		passed = passed && a.Pass
	}
	summary := map[string]any{"pass": passed, "commands": commands, "comparisons": comparisons, "package_assertions": assertions}
	if err := saveCacheEvidence(filepath.Join(out, "summary.json"), summary); err != nil {
		return err
	}
	if err := writeCacheJSON(stdout, summary); err != nil {
		return err
	}
	if !passed {
		return fmt.Errorf("%w; see %s", errCachePackageComparison, filepath.Join(out, "summary.json"))
	}
	return nil
}

func executeCacheCommand(out, name, dir string, env, argv []string) (cacheCommandRecord, error) {
	logPath := filepath.Join(out, name+".log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return cacheCommandRecord{}, err
	}
	defer log.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, log, log
	start := time.Now()
	r := cacheCommandRecord{Dir: dir, Args: argv, Started: start.UTC().Format(time.RFC3339Nano), Log: logPath}
	fmt.Fprintf(log, "started: %s\ncwd: %s\ncommand: %q\n", r.Started, dir, argv)
	runErr := cmd.Run()
	r.Finished, r.Seconds = time.Now().UTC().Format(time.RFC3339Nano), time.Since(start).Seconds()
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return r, runErr
		}
		r.Exit, r.Error = exitErr.ExitCode(), runErr.Error()
		if ctx.Err() != nil {
			r.Error = ctx.Err().Error()
		}
	}
	fmt.Fprintf(log, "finished: %s\nexit: %d\nseconds: %.6f\n", r.Finished, r.Exit, r.Seconds)
	if err := saveCacheEvidence(filepath.Join(out, name+"-command.json"), r); err != nil {
		return r, err
	}
	return r, nil
}

func cacheBenchmarkEnv(key, value string, env []string) []string {
	result := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, key+"=") {
			result = append(result, entry)
		}
	}
	return append(result, key+"="+value)
}

func saveCacheEvidence(name string, value any) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	writeErr := writeCacheJSON(f, value)
	closeErr := f.Close()
	return errors.Join(writeErr, closeErr)
}

func saveCacheState(name, root string) error {
	state, err := inspectCache(root)
	if err != nil {
		return err
	}
	return saveCacheEvidence(name, state)
}

// Both paths are owned directories below this invocation's new -out. The copy
// preserves file times so restoring a seed does not itself change its inputs.
func copyCacheTree(src, dst string) error {
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == src {
			return nil
		}
		rel, err := filepath.Rel(src, name)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.Mkdir(target, 0o700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("nonregular seed cache file: %s", name)
		}
		in, err := os.Open(name)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		err = errors.Join(copyErr, in.Close(), out.Close())
		if err != nil {
			return err
		}
		return os.Chtimes(target, info.ModTime(), info.ModTime())
	})
}

func cachePackageOutcomes(logPath string) (map[string]string, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	outcomes := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cache ") {
			continue
		}
		pkg, result, ok := strings.Cut(strings.TrimPrefix(line, "cache "), ": ")
		if !ok {
			return nil, fmt.Errorf("unrecognized cache package line %q", line)
		}
		status, _, _ := strings.Cut(result, " ")
		if _, exists := outcomes[pkg]; exists {
			return nil, fmt.Errorf("duplicate cache package line for %s", pkg)
		}
		outcomes[pkg] = status
	}
	return outcomes, scanner.Err()
}
