package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/report"
)

func cachePut(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

type cacheFixture struct{ module, dependency, cache string }

func newCacheFixture(t *testing.T) cacheFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := cacheFixture{filepath.Join(root, "module"), filepath.Join(root, "dependency"), filepath.Join(root, "cache")}
	cachePut(t, filepath.Join(f.dependency, "go.mod"), "module example.test/dependency\n\ngo 1.25\n")
	cachePut(t, filepath.Join(f.dependency, "value.go"), "package dependency\nfunc Value() int { return 0 }\n")
	cachePut(t, filepath.Join(f.module, "go.mod"), "module example.test/cache\n\ngo 1.25\nrequire example.test/dependency v0.0.0\nreplace example.test/dependency => "+filepath.ToSlash(f.dependency)+"\n")
	cachePut(t, filepath.Join(f.module, "a", "a.go"), "package a\nimport (\"embed\"; \"example.test/dependency\")\n//go:embed assets/*.txt\nvar Assets embed.FS\nfunc Add(x, y int) int { return x + y + dependency.Value() }\nconst Stable = 1 + 2\n")
	cachePut(t, filepath.Join(f.module, "a", "assets", "one.txt"), "asset")
	cachePut(t, filepath.Join(f.module, "a", "testdata", "input"), "check")
	if err := os.MkdirAll(filepath.Join(f.module, "a", "testdata", "list"), 0o755); err != nil {
		t.Fatal(err)
	}
	cachePut(t, filepath.Join(f.module, "a", "a_test.go"), `package a_test
import ("os"; "testing"; "example.test/cache/a")
func TestAdd(t *testing.T) {
 data, err := os.ReadFile("testdata/input"); if err != nil { t.Fatal(err) }
 _, _ = os.Stat("testdata/optional")
 if _, err := a.Assets.ReadFile("assets/one.txt"); err != nil { t.Fatal(err) }
 got := a.Add(2, 3)
 if string(data) == "check" && os.Getenv("CACHE_RELAX") != "yes" {
  if got != 5 || a.Stable != 3 { t.Fatal("wrong result") }
 }
}
`)
	cachePut(t, filepath.Join(f.module, "b", "b.go"), "package b\nfunc Add(x, y int) int { return x + y }\n")
	cachePut(t, filepath.Join(f.module, "b", "b_test.go"), "package b\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2, 3) != 5 { t.Fatal(\"wrong result\") } }\n")
	return f
}

func cacheRun(t *testing.T, f cacheFixture, cached bool, env []string, extra ...string) (outcome, report.Result) {
	t.Helper()
	reportPath := filepath.Join(t.TempDir(), "report.json")
	// These compare cache semantics, not timeout policy. Give the tiny fixture
	// enough measured-time margin while other packages compile in go test ./....
	// Intentional timeout cases override this with the production coefficient.
	args := []string{"--workers", "2", "--timeout-coefficient", "1000", "-o", reportPath}
	if cached {
		args = append(args, "--cache", "--cache-dir", f.cache)
	}
	args = append(args, extra...)
	args = append(args, filepath.Join(f.module, "a"), filepath.Join(f.module, "b"))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd, stdout, stderr := startEnv(ctx, env, args...)
	// Test environments must distinguish unset and empty without inheriting a
	// developer's CACHE_RELAX. The explicit env arguments above take priority.
	var clean []string
	for _, kv := range cmd.Env {
		if !strings.HasPrefix(kv, "CACHE_RELAX=") && !strings.HasPrefix(kv, "CACHE_EXTRA=") {
			clean = append(clean, kv)
		}
	}
	cmd.Env = append(clean, env...)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("cache CLI did not finish: %s\n%s", stdout, stderr)
	}
	out := outcome{stdout.String(), stderr.String(), exitCode(t, err)}
	if _, err := os.Stat(reportPath); err != nil {
		return out, report.Result{}
	}
	return out, readReport(t, reportPath)
}

func cacheAssertSuccess(t *testing.T, out outcome) {
	t.Helper()
	if out.code != 0 {
		t.Fatalf("exit %d\n%s\n%s", out.code, out.stdout, out.stderr)
	}
	if !strings.HasPrefix(lastLine(out.stdout), "builds: ") {
		t.Fatal("build summary is not final", out.stdout)
	}
}
func cacheAssertState(t *testing.T, out outcome, pkg, state string) {
	t.Helper()
	prefix := "cache example.test/cache/" + pkg + ": " + state
	for _, line := range strings.Split(out.stdout, "\n") {
		if line == prefix || strings.HasPrefix(line, prefix+" (") {
			return
		}
	}
	t.Fatalf("package %s did not %s:\n%s\n%s", pkg, state, out.stdout, out.stderr)
}
func cacheAssertRerun(t *testing.T, out outcome, pkg string) {
	t.Helper()
	if strings.Contains(out.stdout, "cache example.test/cache/"+pkg+": hit") {
		t.Fatalf("changed %s reused:\n%s", pkg, out.stdout)
	}
}
func cacheAssertVerdicts(t *testing.T, a, b report.Result) {
	t.Helper()
	if !reflect.DeepEqual(a.Files, b.Files) {
		t.Fatalf("verdicts differ\n%#v\n%#v", a.Files, b.Files)
	}
}
func cacheEntries(t *testing.T, root string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, "results-v1", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestCacheCLIIndependentPackagesAndRuntimeVerdicts(t *testing.T) {
	f := newCacheFixture(t)
	plain, expected := cacheRun(t, f, false, nil)
	cacheAssertSuccess(t, plain)
	if strings.Contains(plain.stdout, "cache ") {
		t.Fatal("no-cache output mentioned cache")
	}
	if _, err := os.Stat(f.cache); !os.IsNotExist(err) {
		t.Fatalf("no-cache accessed root: %v", err)
	}
	initial, first := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, initial)
	cacheAssertVerdicts(t, expected, first)
	hit, reused := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, hit)
	cacheAssertVerdicts(t, expected, reused)
	cacheAssertState(t, hit, "a", "hit")
	cacheAssertState(t, hit, "b", "hit")
	if lastLine(hit.stdout) != "builds: 2 embedded + 0 fallback" {
		t.Fatal("hit did not skip fallback builds", hit.stdout)
	}
	// Same-size, same-mtime data changes must change the actual verdicts, not
	// blindly echo the previously saved KILLED rows.
	path := filepath.Join(f.module, "a", "testdata", "input")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cachePut(t, path, "loose")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed, got := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, changed)
	cacheAssertRerun(t, changed, "a")
	cacheAssertState(t, changed, "b", "hit")
	plainChanged, now := cacheRun(t, f, false, nil)
	cacheAssertSuccess(t, plainChanged)
	cacheAssertVerdicts(t, got, now)
	if reflect.DeepEqual(expected.Files, got.Files) {
		t.Fatal("runtime change did not exercise different verdicts")
	}
	cachePut(t, path, "check")
	envChanged, byEnv := cacheRun(t, f, true, []string{"CACHE_RELAX=yes"})
	cacheAssertSuccess(t, envChanged)
	cacheAssertRerun(t, envChanged, "a")
	cacheAssertState(t, envChanged, "b", "hit")
	plainEnv, wantEnv := cacheRun(t, f, false, []string{"CACHE_RELAX=yes"})
	cacheAssertSuccess(t, plainEnv)
	cacheAssertVerdicts(t, byEnv, wantEnv)
	if reflect.DeepEqual(expected.Files, byEnv.Files) {
		t.Fatal("environment did not change verdicts")
	}
}

func TestCacheCLIBuildClosureAndPolicies(t *testing.T) {
	f := newCacheFixture(t)
	out, _ := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	for _, tc := range []struct {
		name   string
		change func()
	}{
		{"source", func() { replaceInFile(t, filepath.Join(f.module, "a", "a.go"), "x + y", "y + x") }},
		{"external test", func() { replaceInFile(t, filepath.Join(f.module, "a", "a_test.go"), "wrong result", "wrong value") }},
		{"local replacement", func() {
			cachePut(t, filepath.Join(f.dependency, "value.go"), "package dependency\nfunc Value() int { return 0 /* changed */ }\n")
		}},
		{"embed set addition", func() { cachePut(t, filepath.Join(f.module, "a", "assets", "two.txt"), "second") }},
		{"embed deletion", func() {
			if err := os.Remove(filepath.Join(f.module, "a", "assets", "one.txt")); err != nil {
				t.Fatal(err)
			}
			replaceInFile(t, filepath.Join(f.module, "a", "a_test.go"), "assets/one.txt", "assets/two.txt")
		}},
		{"fallback source", func() { replaceInFile(t, filepath.Join(f.module, "a", "a.go"), "1 + 2", "3 + 0") }},
		{"build input addition", func() { cachePut(t, filepath.Join(f.module, "a", "extra.go"), "package a\nconst Extra = 42\n") }},
		{"build input deletion", func() {
			if err := os.Remove(filepath.Join(f.module, "a", "extra.go")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			out, got := cacheRun(t, f, true, nil)
			cacheAssertSuccess(t, out)
			cacheAssertRerun(t, out, "a")
			cacheAssertState(t, out, "b", "hit")
			plain, want := cacheRun(t, f, false, nil)
			cacheAssertSuccess(t, plain)
			cacheAssertVerdicts(t, got, want)
		})
	}
	for _, extra := range [][]string{{"--workers", "1"}, {"--timeout-coefficient", "11"}} {
		out, _ := cacheRun(t, f, true, nil, extra...)
		cacheAssertSuccess(t, out)
		cacheAssertRerun(t, out, "a")
		cacheAssertRerun(t, out, "b")
	}
	// A build-tag-selected file is picked up by the current set resolution.
	cachePut(t, filepath.Join(f.module, "a", "tagged.go"), "//go:build cachetag\n\npackage a\nconst Tagged = 42\n")
	out, _ = cacheRun(t, f, true, []string{"GOFLAGS=-tags=cachetag"})
	cacheAssertSuccess(t, out)
	cacheAssertRerun(t, out, "a")
}

func TestCacheCLIRuntimeMembershipAndEnvironmentStates(t *testing.T) {
	f := newCacheFixture(t)
	out, _ := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	for _, change := range []func(){
		func() { cachePut(t, filepath.Join(f.module, "a", "testdata", "optional"), "new") },
		func() {
			if err := os.Remove(filepath.Join(f.module, "a", "testdata", "optional")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		change()
		out, _ = cacheRun(t, f, true, nil)
		cacheAssertSuccess(t, out)
		cacheAssertRerun(t, out, "a")
		cacheAssertState(t, out, "b", "hit")
	}
	out, _ = cacheRun(t, f, true, []string{"CACHE_RELAX="})
	cacheAssertSuccess(t, out)
	cacheAssertRerun(t, out, "a")
	cacheAssertState(t, out, "b", "hit")
	replaceInFile(t, filepath.Join(f.module, "a", "a_test.go"), "got := a.Add(2, 3)", "_, _ = os.ReadDir(\"testdata/list\")\n got := a.Add(2, 3)")
	out, _ = cacheRun(t, f, true, []string{"CACHE_RELAX="})
	cacheAssertSuccess(t, out)
	cachePut(t, filepath.Join(f.module, "a", "testdata", "list", "added"), "new")
	out, _ = cacheRun(t, f, true, []string{"CACHE_RELAX="})
	cacheAssertSuccess(t, out)
	cacheAssertRerun(t, out, "a")
	cacheAssertState(t, out, "b", "hit")
	// Replace a read file with a link, then point it elsewhere. Either miss or
	// conservative bypass is valid; returning stale results is not.
	input := filepath.Join(f.module, "a", "testdata", "input")
	cachePut(t, filepath.Join(f.module, "a", "testdata", "target1"), "check")
	cachePut(t, filepath.Join(f.module, "a", "testdata", "target2"), "loose")
	if err := os.Remove(input); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target1", input); err != nil {
		t.Fatal(err)
	}
	out, _ = cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertRerun(t, out, "a")
	if err := os.Remove(input); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target2", input); err != nil {
		t.Fatal(err)
	}
	out, got := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertRerun(t, out, "a")
	plain, want := cacheRun(t, f, false, nil)
	cacheAssertSuccess(t, plain)
	cacheAssertVerdicts(t, got, want)
}

func TestCacheCLICorruptAndStorageFailures(t *testing.T) {
	f := newCacheFixture(t)
	out, expected := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	entries := cacheEntries(t, f.cache)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2: %s", len(entries), out.stdout)
	}
	for _, path := range entries {
		cachePut(t, path, "{broken")
	}
	out, got := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertVerdicts(t, expected, got)
	cacheAssertRerun(t, out, "a")
	cacheAssertRerun(t, out, "b")
	for _, path := range cacheEntries(t, f.cache) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var entry map[string]any
		if err := json.Unmarshal(data, &entry); err != nil {
			t.Fatal(err)
		}
		entry["schema"] = 999
		data, err = json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, got = cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertVerdicts(t, expected, got)
	cacheAssertRerun(t, out, "a")
	f.cache = filepath.Join(t.TempDir(), "not-a-directory")
	cachePut(t, f.cache, "file")
	out, got = cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertVerdicts(t, expected, got)
	if strings.Count(out.stderr, "result cache unavailable") != 1 {
		t.Fatal("storage failure was not notified once", out.stderr)
	}
}

func TestCacheCLIUsageAndNoCacheIO(t *testing.T) {
	f := newCacheFixture(t)
	for _, extra := range [][]string{{"--cache-dir", f.cache}, {"--cache", "--cache-dir", filepath.Join(f.module, "cache")}} {
		out, _ := cacheRun(t, f, false, nil, extra...)
		if out.code != exitError {
			t.Fatalf("usage error exited %d: %s", out.code, out.stdout)
		}
	}
	link := filepath.Join(t.TempDir(), "module-link")
	if err := os.Symlink(f.module, link); err != nil {
		t.Fatal(err)
	}
	out, _ := cacheRun(t, f, false, nil, "--cache", "--cache-dir", filepath.Join(link, "new-cache"))
	if out.code != exitError {
		t.Fatalf("symlink-inside root accepted: %s", out.stdout)
	}
	// An unusable default root must be completely irrelevant without --cache.
	// Keep Go's own build cache usable when XDG_CACHE_HOME points at a file.
	goCache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("resolve Go build cache: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "file")
	cachePut(t, bad, "not a directory")
	out, _ = cacheRun(t, f, false, []string{"GOCACHE=" + strings.TrimSpace(string(goCache)), "XDG_CACHE_HOME=" + bad})
	cacheAssertSuccess(t, out)
	if strings.Contains(out.stderr, "cache") {
		t.Fatal("no-cache tried storage", out.stderr)
	}
}

func TestCacheCLIDiffSelection(t *testing.T) {
	dir := committed(t, "basic")
	cache := t.TempDir()
	replaceInFile(t, filepath.Join(dir, "basic.go"), "return a + b", "return b + a")
	plain, expected := runOn(t, dir, "--diff", "HEAD")
	cacheAssertSuccess(t, plain)
	initial, got := runOn(t, dir, "--cache", "--cache-dir", cache, "--diff", "HEAD")
	cacheAssertSuccess(t, initial)
	cacheAssertVerdicts(t, expected, got)
	hit, got := runOn(t, dir, "--cache", "--cache-dir", cache, "--diff", "HEAD")
	cacheAssertSuccess(t, hit)
	cacheAssertVerdicts(t, expected, got)
	if !strings.Contains(hit.stdout, ": hit\n") {
		t.Fatal("diff did not hit", hit.stdout)
	}
	replaceInFile(t, filepath.Join(dir, "basic.go"), "return x / 2", "return (x) / 2")
	changed, got := runOn(t, dir, "--cache", "--cache-dir", cache, "--diff", "HEAD")
	cacheAssertSuccess(t, changed)
	plain, expected = runOn(t, dir, "--diff", "HEAD")
	cacheAssertSuccess(t, plain)
	cacheAssertVerdicts(t, expected, got)
	if strings.Contains(changed.stdout, ": hit\n") {
		t.Fatal("changed diff selection hit", changed.stdout)
	}
}

func TestCacheCLIBaselineFailurePublishesNothing(t *testing.T) {
	f := newCacheFixture(t)
	replaceInFile(t, filepath.Join(f.module, "b", "b_test.go"), "!= 5", "!= 6")
	out, _ := cacheRun(t, f, true, nil)
	if out.code != exitBaseline || len(cacheEntries(t, f.cache)) != 0 {
		t.Fatalf("failed baseline published cache or wrong exit: %d, %s", out.code, out.stderr)
	}
}

func TestCacheCLIInterruptedRunPublishesNothing(t *testing.T) {
	f := newCacheFixture(t)
	cachePut(t, filepath.Join(f.module, "a", "a_test.go"), "package a\nimport (\"os\"; \"testing\"; \"time\")\nfunc TestWait(t *testing.T) { _ = Add(2,3); if err := os.WriteFile(os.Getenv(\"CACHE_READY\"), []byte(\"ready\"), 0600); err != nil { t.Fatal(err) }; time.Sleep(time.Minute) }\n")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ready := filepath.Join(t.TempDir(), "ready")
	reportPath := filepath.Join(t.TempDir(), "report.json")
	cmd := exec.CommandContext(ctx, gokaijuBin, "--cache", "--cache-dir", f.cache, "-o", reportPath, filepath.Join(f.module, "a"))
	cmd.Env = append(cleanEnv(), "CACHE_READY="+ready)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			_ = cmd.Wait()
			t.Fatal("baseline did not reach interruption marker", output.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	if ctx.Err() != nil || exitCode(t, err) != exitError {
		t.Fatal("interruption did not complete cleanly", output.String())
	}
	if len(cacheEntries(t, f.cache)) != 0 {
		t.Fatal("interrupted run published entries")
	}
	if _, err := os.Stat(reportPath); !os.IsNotExist(err) {
		t.Fatal("interrupted run wrote a report", err)
	}
}

func TestCacheCLIAbnormalMutantsNeverPublishPackage(t *testing.T) {
	for _, mode := range []string{"panic", "exit1", "exit2", "signal", "timeout", "dirty"} {
		t.Run(mode, func(t *testing.T) {
			f := newCacheFixture(t)
			cachePut(t, filepath.Join(f.module, "a", "a_test.go"), `package a
import ("os"; "syscall"; "testing"; "time")
func TestAdd(t *testing.T) {
 got := Add(2,3)
 if os.Getenv("GOKAIJU_MUTANT") != "0" {
  switch os.Getenv("CACHE_MODE") {
  case "panic": panic("mutant panic")
  case "exit1": os.Exit(1)
  case "exit2": os.Exit(2)
  case "signal": _ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
  case "timeout": time.Sleep(time.Minute)
  case "dirty": _ = os.WriteFile("leftover", []byte("dirty"), 0600)
  }
 }
 if got != 5 || Stable != 3 { t.Fatal("wrong result") }
}
`)
			env := []string{"CACHE_MODE=" + mode}
			var extra []string
			if mode == "timeout" {
				extra = []string{"--timeout-coefficient", "10"}
			}
			plain, want := cacheRun(t, f, false, env, extra...)
			cacheAssertSuccess(t, plain)
			initial, got := cacheRun(t, f, true, env, extra...)
			cacheAssertSuccess(t, initial)
			cacheAssertVerdicts(t, want, got)
			cacheAssertState(t, initial, "a", "bypass")
			again, got := cacheRun(t, f, true, env, extra...)
			cacheAssertSuccess(t, again)
			cacheAssertVerdicts(t, want, got)
			cacheAssertState(t, again, "a", "bypass")
			cacheAssertState(t, again, "b", "hit")
			if len(cacheEntries(t, f.cache)) != 1 {
				t.Fatal("abnormal package published an entry", again.stdout)
			}
		})
	}
}

func TestCacheCLISeedRootIsNotAnInput(t *testing.T) {
	f := newCacheFixture(t)
	out, want := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	other := filepath.Join(t.TempDir(), "isolated-cache")
	if err := os.CopyFS(other, os.DirFS(f.cache)); err != nil {
		t.Fatal(err)
	}
	f.cache = other
	out, got := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertVerdicts(t, want, got)
	cacheAssertState(t, out, "a", "hit")
	cacheAssertState(t, out, "b", "hit")
}

func TestCacheCLIReportFailureDoesNotPublish(t *testing.T) {
	for _, cached := range []bool{false, true} {
		f := newCacheFixture(t)
		out, _ := cacheRun(t, f, cached, nil, "-o", t.TempDir())
		if out.code != exitError || out.stdout != "" || !strings.Contains(out.stderr, "gokaiju: write report:") {
			t.Fatalf("report failure changed behavior: %#v", out)
		}
		if len(cacheEntries(t, f.cache)) != 0 {
			t.Fatal("report failure published entries")
		}
	}
	// A previously complete seed must remain unchanged on the same error.
	f := newCacheFixture(t)
	out, _ := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	before := map[string]string{}
	for _, path := range cacheEntries(t, f.cache) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = string(data)
	}
	cachePut(t, filepath.Join(f.module, "a", "testdata", "input"), "loose")
	out, _ = cacheRun(t, f, true, nil, "-o", t.TempDir())
	if out.code != exitError {
		t.Fatal("report failure succeeded")
	}
	for path, want := range before {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatal("report failure replaced existing entry", err)
		}
	}
}

func TestCacheCLIFallbackOnlyEditChangesVerdict(t *testing.T) {
	f := newCacheFixture(t)
	out, initial := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	// The ordinary constant remains 3; only the individually built mutation
	// changes from -1 (KILLED) to 3 (LIVED). The common binary is not enough.
	replaceInFile(t, filepath.Join(f.module, "a", "a.go"), "1 + 2", "3 + 0")
	out, changed := cacheRun(t, f, true, nil)
	cacheAssertSuccess(t, out)
	cacheAssertRerun(t, out, "a")
	cacheAssertState(t, out, "b", "hit")
	plain, want := cacheRun(t, f, false, nil)
	cacheAssertSuccess(t, plain)
	cacheAssertVerdicts(t, changed, want)
	constantStatus := func(r report.Result) string {
		for _, file := range r.Files {
			if file.Filename == "a/a.go" {
				for _, m := range file.Mutations {
					if m.Line == 6 {
						return m.Status
					}
				}
			}
		}
		return ""
	}
	if constantStatus(initial) != "KILLED" || constantStatus(changed) != "LIVED" {
		t.Fatalf("fallback edit did not exercise changed verdicts: %q -> %q", constantStatus(initial), constantStatus(changed))
	}
}

func TestCacheCLIReportChangingObservedInputIsNotStored(t *testing.T) {
	f := newCacheFixture(t)
	out, _ := cacheRun(t, f, true, nil, "-o", filepath.Join(f.module, "a", "testdata", "input"))
	cacheAssertSuccess(t, out)
	cacheAssertState(t, out, "a", "bypass")
	if len(cacheEntries(t, f.cache)) != 1 {
		t.Fatal("stored stale observed report input", out.stdout)
	}
}
