package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCacheCompareExactStatusesAndIdentities(t *testing.T) {
	const report = `{"go_module":"example.com/cache","files":[{"file_name":"a/a.go","mutations":[{"type":"CONDITIONALS_NEGATION","status":"TIMED OUT","line":3,"column":9}]}]}`
	for _, tc := range []struct {
		name, other string
		exit        int
		wantCode    int
	}{
		{"identical timeout is retained", report, 0, 0},
		{"timeout is not killed", strings.ReplaceAll(report, "TIMED OUT", "KILLED"), 0, 1},
		{"location differs", strings.ReplaceAll(report, `"column":9`, `"column":10`), 0, 1},
		{"operator differs", strings.ReplaceAll(report, "CONDITIONALS_NEGATION", "CONDITIONALS_BOUNDARY"), 0, 1},
		{"file differs", strings.ReplaceAll(report, "a/a.go", "b/b.go"), 0, 1},
		{"exit differs", report, 1, 1},
		{"module differs", strings.ReplaceAll(report, "example.com/cache", "example.com/other"), 0, 1},
		{"unknown status is not normalized", strings.ReplaceAll(report, "TIMED OUT", "TIMED_OUT"), 0, 2},
		{"missing identity", `{"go_module":"example.com/cache","files":[]}`, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ref := write(t, dir, "ref.json", report)
			other := write(t, dir, "other.json", tc.other)
			var stdout, stderr bytes.Buffer
			code := runCacheCompare([]string{"-ref", ref, "-other", other, "-ref-exit", "0", "-other-exit", string(rune('0' + tc.exit))}, &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("exit=%d want=%d stdout=%s stderr=%s", code, tc.wantCode, &stdout, &stderr)
			}
			var comparison cacheComparison
			if err := json.Unmarshal(stdout.Bytes(), &comparison); err != nil {
				t.Fatal(err)
			}
			if comparison.Equal != (tc.wantCode == 0) {
				t.Fatalf("equal=%v exit=%d", comparison.Equal, code)
			}
		})
	}
}

func TestCacheCompareEmptyMissingAndDuplicateReports(t *testing.T) {
	dir := t.TempDir()
	empty := write(t, dir, "empty.json", `{"go_module":"example.com/cache","files":[]}`)
	if c := compareCacheReports(empty, empty, 0, 0); !c.Equal || c.RefMutants != 0 {
		t.Fatalf("empty diff reports should match explicitly: %+v", c)
	}
	if c := compareCacheReports(empty, filepath.Join(dir, "missing.json"), 0, 0); c.Equal || len(c.Errors) != 1 {
		t.Fatalf("missing report must not look equal: %+v", c)
	}
	duplicate := write(t, dir, "duplicate.json", `{"go_module":"example.com/cache","files":[{"file_name":"a.go","mutations":[{"type":"ARITHMETIC_BASE","status":"KILLED","line":1,"column":2},{"type":"ARITHMETIC_BASE","status":"KILLED","line":1,"column":2}]}]}`)
	if c := compareCacheReports(duplicate, duplicate, 0, 0); c.Equal || len(c.Errors) != 2 {
		t.Fatalf("duplicate identities must be visible errors: %+v", c)
	}
}

func TestCacheStateAndSeedCopy(t *testing.T) {
	dir := t.TempDir()
	missing, err := inspectCache(filepath.Join(dir, "missing"))
	if err != nil || missing.Exists || missing.Entries != 0 || len(missing.Files) != 0 {
		t.Fatalf("missing state=%+v err=%v", missing, err)
	}
	live := filepath.Join(dir, "live")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	empty, err := inspectCache(live)
	if err != nil || !empty.Exists || empty.Entries != 0 {
		t.Fatalf("empty seed=%+v err=%v", empty, err)
	}
	entryDir := filepath.Join(live, "results-v1", "project")
	if err := os.MkdirAll(entryDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entry := write(t, entryDir, "package.json", `{"actual":"entry bytes"}`)
	if err := os.Chmod(entry, 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1234567890, 0)
	if err := os.Chtimes(entry, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(dir, "seed")
	if err := copyCacheTree(live, seed); err != nil {
		t.Fatal(err)
	}
	before, err := inspectCache(live)
	if err != nil {
		t.Fatal(err)
	}
	after, err := inspectCache(seed)
	if err != nil {
		t.Fatal(err)
	}
	if before.Entries != 1 || after.Entries != 1 || !reflect.DeepEqual(before.Files, after.Files) {
		t.Fatalf("seed differs: before=%+v after=%+v", before, after)
	}
	info, err := os.Stat(filepath.Join(seed, "results-v1", "project", "package.json"))
	if err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("mtime was not preserved: info=%v err=%v", info, err)
	}
	if err := copyCacheTree(live, seed); !os.IsExist(err) {
		t.Fatalf("existing snapshot must not be overwritten: %v", err)
	}
}

func TestCachePackageOutcomes(t *testing.T) {
	dir := t.TempDir()
	log := write(t, dir, "run.log", "started: 123\ncache: 1 hit packages, 2 reused mutants\ncache example.com/m/a: miss (build inputs changed)\ncache example.com/m/b: hit\ncache example.com/m/c: bypass (incomplete log)\nbuilds: 2 embedded + 0 fallback\n")
	got, err := cachePackageOutcomes(log)
	want := map[string]string{"example.com/m/a": "miss", "example.com/m/b": "hit", "example.com/m/c": "bypass"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("outcomes=%v err=%v want=%v", got, err, want)
	}
}

func TestCachePackagesRefusesExistingOutput(t *testing.T) {
	dir := t.TempDir()
	binary := write(t, dir, "binary", "not executed")
	out := filepath.Join(dir, "existing")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := write(t, out, "evidence", "keep")
	if err := cachePackages(binary, out, 2, &bytes.Buffer{}); err == nil {
		t.Fatal("existing evidence was accepted")
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "keep" {
		t.Fatalf("existing evidence changed: %q %v", data, err)
	}
}
