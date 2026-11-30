package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

func cacheModule(t *testing.T, tests string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"go.mod": "module example.test/pipelinecache\n\ngo 1.25\n", "p.go": "package p\nfunc Add(a, b int) int { return a + b }\nconst Constant = 1 + 2\n", "p_test.go": tests} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCacheHitSkipsMeasureAndFallbackWithoutNilProfileConfusion(t *testing.T) {
	dir := cacheModule(t, "package p\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2,3) != 5 || Constant != 3 { t.Fatal(\"wrong value\") } }\n")
	opts := Options{Workers: 2, Cache: true, CacheDir: t.TempDir()}
	first, err := Run(context.Background(), []string{dir}, opts)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(context.Background(), []string{dir}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if second.Cache.Hits != 1 || second.Cache.Reused != len(statuses(second)) {
		t.Fatalf("hit stats = %+v", second.Cache)
	}
	if !reflect.DeepEqual(first.Report.Files, second.Report.Files) {
		t.Fatal("cached verdicts changed")
	}
	if first.FallbackBuilds == 0 || second.FallbackBuilds != 0 || second.Sandbox.Copies != 0 || second.Sandbox.Compares != 0 || second.EmbeddedBuilds != 1 {
		t.Fatalf("hit executed work: first fallback=%d second=%+v", first.FallbackBuilds, second)
	}
	for _, f := range second.Report.Files {
		for _, m := range f.Mutations {
			if m.Status == string(mutant.NotCovered) {
				t.Fatal("hit treated as nil-profile NOT COVERED")
			}
		}
	}
}

func TestCacheIntermediateSoloTimeoutPreventsStorage(t *testing.T) {
	dir := cacheModule(t, `package p
import ("testing"; "time")
var ready bool
func TestA_Prepare(t *testing.T) {
 if Add(2,3) != 5 || Constant != 3 { t.Fatal("wrong value") }
 time.Sleep(250*time.Millisecond)
 ready = true
}
func TestB_Ordered(t *testing.T) {
 if !ready { time.Sleep(time.Hour) }
 if Add(2,3) != 5 || Constant != 3 { t.Fatal("wrong value") }
}
`)
	// Add mutants are killed by the measured solo TestA; the fallback constant
	// is killed by TestA at the start of the whole suite. Only unmutated solo
	// TestB waits for missing preparation. TestA's normal delay gives final
	// checks startup margin even when other packages are compiling.
	opts := Options{Workers: 2, TimeoutCoefficient: 10, Cache: true, CacheDir: t.TempDir()}
	for range 2 {
		out, err := Run(context.Background(), []string{dir}, opts)
		if err != nil {
			t.Fatal(err)
		}
		if out.Cache.Hits != 0 || len(out.Cache.Packages) != 1 || out.Cache.Packages[0].State != "bypass" || out.Cache.Packages[0].Reason != "abnormal or incomplete test execution" {
			t.Fatalf("intermediate timeout admitted: %+v", out.Cache)
		}
		if len(statuses(out)) != 2 {
			t.Fatalf("fixture must exercise both embedded and fallback mutations: %v", statuses(out))
		}
		for _, f := range out.Report.Files {
			for _, m := range f.Mutations {
				if m.Status == string(mutant.TimedOut) {
					t.Fatal("fixture must time out only in the discarded solo attempt")
				}
				if m.Status != string(mutant.Killed) {
					t.Fatalf("mutant checks did not finish with a detection: %+v", m)
				}
			}
		}
	}
}

func TestCacheAllPrepareBeforeMutationAndFailurePublishesNothing(t *testing.T) {
	dir := cacheModule(t, "package p\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2,3) != 5 { t.Fatal(\"wrong value\") } }\n")
	red := filepath.Join(dir, "red")
	if err := os.Mkdir(red, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(red, "red.go"), []byte("package red\nfunc Add(a,b int) int { return a+b }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(red, "red_test.go"), []byte("package red\nimport \"testing\"\nfunc TestRed(t *testing.T) { t.Fatal(Add(2,3)) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if _, err := Run(context.Background(), []string{dir, red}, Options{Workers: 2, Cache: true, CacheDir: root}); err == nil {
		t.Fatal("failing baseline succeeded")
	}
	entries, err := filepath.Glob(filepath.Join(root, "results-v1", "*", "*.json"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("published before run succeeded: %v %v", entries, err)
	}
}

func TestCacheDirtySandboxPreventsStorage(t *testing.T) {
	dir := cacheModule(t, "package p\nimport (\"testing\"; \"os\")\nfunc TestAdd(t *testing.T) { _ = os.WriteFile(\"leftover\", []byte(\"x\"), 0600); if Add(2,3) != 5 { t.Fatal(\"wrong value\") } }\n")
	out, err := Run(context.Background(), []string{dir}, Options{Workers: 2, Cache: true, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if out.Sandbox.Discards == 0 || len(out.Cache.Packages) != 1 || out.Cache.Packages[0].State != "bypass" || !strings.Contains(out.Cache.Packages[0].Reason, "sandbox") {
		t.Fatalf("dirty sandbox admitted: %+v", out.Cache)
	}
}
