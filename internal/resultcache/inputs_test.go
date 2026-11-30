package resultcache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
func realTemp(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func input(t *testing.T, op, path string) Input {
	t.Helper()
	d, err := pathDigest(op, path, func(p string) string { return p })
	if err != nil {
		t.Fatal(err)
	}
	return Input{Op: op, Path: path, Digest: d}
}
func unchanged(ins []Input) bool { return Match(ins, func(int, bool) []string { return nil }) }

func TestRuntimeContentAndMetadataInvalidation(t *testing.T) {
	path := filepath.Join(realTemp(t), "input")
	put(t, path, "one")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	in := input(t, "open", path)
	if !unchanged([]Input{in}) {
		t.Fatal("identical input missed")
	}
	put(t, path, "two")
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("same-size, same-mtime content change missed")
	}
	in = input(t, "stat", path)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("permission change missed")
	}
	in = input(t, "stat", path)
	if err := os.Chtimes(path, time.Now(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("mtime change missed")
	}
	in = input(t, "open", path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("deletion missed")
	}
	in = input(t, "stat", path)
	if !unchanged([]Input{in}) {
		t.Fatal("stable missing input missed")
	}
	put(t, path, "new")
	if unchanged([]Input{in}) {
		t.Fatal("missing-to-created change missed")
	}
}

func TestDirectoryAndSymlinkInvalidation(t *testing.T) {
	root := realTemp(t)
	dir := filepath.Join(root, "directory")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := input(t, "open", dir)
	put(t, filepath.Join(dir, "new"), "x")
	if unchanged([]Input{in}) {
		t.Fatal("directory addition missed")
	}
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	put(t, a, "same")
	put(t, b, "same")
	link := filepath.Join(root, "link")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	in = input(t, "stat", link)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, link); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("symlink target change missed")
	}
	parent := filepath.Join(root, "parent")
	if err := os.Symlink(dir, parent); err != nil {
		t.Fatal(err)
	}
	in = input(t, "open", filepath.Join(parent, "new"))
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, parent); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("symlink ancestor change missed")
	}
}

func TestEnvironmentUnsetIsNotEmptyAndNoPlaintext(t *testing.T) {
	in := Input{Op: "getenv", Path: "CACHE_SECRET", Digest: envDigest(nil, "CACHE_SECRET")}
	if !Match([]Input{in}, func(int, bool) []string { return nil }) {
		t.Fatal("unset missed")
	}
	if Match([]Input{in}, func(int, bool) []string { return []string{"CACHE_SECRET="} }) {
		t.Fatal("unset and empty conflated")
	}
	secret := "do-not-persist-this-value"
	in.Digest = envDigest([]string{"CACHE_SECRET=" + secret}, "CACHE_SECRET")
	if strings.Contains(in.Digest, secret) || len(in.Digest) != 64 {
		t.Fatal("environment plaintext persisted")
	}
}

func TestLogAdmissionRequiresNormalFramedCompletion(t *testing.T) {
	module, clone := realTemp(t), realTemp(t)
	for _, tc := range []struct {
		name, log, terminal  string
		exit                 int
		normal, clean, admit bool
	}{
		{"pass", "# test log\n", "PASS", 0, true, true, true},
		{"ordinary fail", "# test log\n", "FAIL", 1, true, true, true},
		{"no terminal", "# test log\n", "", 0, true, true, false},
		{"os exit one", "# test log\n", "", 1, true, true, false},
		{"panic", "# test log\n", "FAIL", 2, true, true, false},
		{"signal", "# test log\n", "FAIL", -1, false, true, false},
		{"timeout valid log", "# test log\n", "PASS", 0, false, true, false},
		{"wrong exit", "# test log\n", "FAIL", 0, true, true, false},
		{"bad header", "not a log\n", "PASS", 0, true, true, false},
		{"partial header", "# test log", "PASS", 0, true, true, false},
		{"partial operation", "# test log\ngetenv HOME", "PASS", 0, true, true, false},
		{"unknown", "# test log\nread data\n", "PASS", 0, true, true, false},
		{"dirty sandbox", "# test log\n", "PASS", 0, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "log")
			put(t, log, tc.log)
			c := NewCollector(module, realTemp(t))
			c.Observe(log, clone, clone, nil, 0, false, tc.exit, tc.terminal, tc.normal, tc.clean)
			inputs, reason := c.Snapshot()
			if (reason == "") != tc.admit {
				t.Fatalf("admission = %v (%s), want %v", reason == "", reason, tc.admit)
			}
			if tc.admit && len(inputs) == 0 {
				t.Fatal("GODEBUG was not included")
			}
		})
	}
}

func TestLogMappingAndIntermediateAttemptPoison(t *testing.T) {
	module, clone := realTemp(t), realTemp(t)
	original, copied := filepath.Join(module, "data"), filepath.Join(clone, "data")
	put(t, original, "stable")
	put(t, copied, "stable")
	fi, err := os.Stat(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(copied, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "log")
	put(t, log, "# test log\nopen data\nstat missing\ngetenv CACHE_INPUT\n")
	c := NewCollector(module, realTemp(t))
	env := []string{"CACHE_INPUT=one"}
	c.Observe(log, clone, clone, env, 0, false, 0, "PASS", true, true)
	inputs, reason := c.Snapshot()
	if reason != "" {
		t.Fatal(reason)
	}
	if !Match(inputs, func(int, bool) []string { return env }) {
		t.Fatal("mapped input does not match original")
	}
	for _, in := range inputs {
		if strings.Contains(in.Path, clone) {
			t.Fatal("persisted sandbox path", in.Path)
		}
	}
	// Even a discarded solo attempt poisons a later otherwise complete result.
	c.Observe(log, clone, clone, env, 0, false, 2, "", false, true)
	c.Observe(log, clone, clone, env, 0, false, 0, "PASS", true, true)
	if _, reason := c.Snapshot(); reason == "" {
		t.Fatal("intermediate timeout/abnormal execution forgotten")
	}
}

func TestUnmappableInputsBypassWholePackage(t *testing.T) {
	module, clone := realTemp(t), realTemp(t)
	put(t, filepath.Join(clone, "generated"), "new")
	outside := filepath.Join(realTemp(t), "outside")
	put(t, outside, "temporary")
	for _, op := range []string{"getenv PWD", "getenv GOTMPDIR", "getenv GOKAIJU_COVER", "open generated", "open " + outside, "chdir absent"} {
		t.Run(op, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "log")
			put(t, log, "# test log\n"+op+"\n")
			c := NewCollector(module, realTemp(t))
			c.Observe(log, clone, clone, nil, 0, false, 0, "PASS", true, true)
			if _, reason := c.Snapshot(); reason == "" {
				t.Fatal("unprovable input admitted")
			}
		})
	}
}

func TestCollectorStrictDirectoryMetadataAndMembership(t *testing.T) {
	module, clone := realTemp(t), realTemp(t)
	original, copied := filepath.Join(module, "dir"), filepath.Join(clone, "dir")
	for _, root := range []string{original, copied} {
		put(t, filepath.Join(root, "file"), "same")
	}
	// Unlike the production sandbox, this boundary fixture deliberately
	// presents truly identical input metadata. Production copy differences
	// must remain a visible bypass, not be normalized by the collector.
	for _, rel := range []string{"file", "."} {
		info, err := os.Stat(filepath.Join(original, rel))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(copied, rel), info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(copied, rel), info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(t.TempDir(), "log")
	put(t, log, "# test log\nopen dir\n")
	c := NewCollector(module, realTemp(t))
	c.Observe(log, clone, clone, nil, 0, false, 0, "PASS", true, true)
	inputs, reason := c.Snapshot()
	if reason != "" {
		t.Fatal("identical directory fixture rejected:", reason)
	}
	if !unchanged(inputs) {
		t.Fatal("identical directory did not match")
	}
	put(t, filepath.Join(original, "added"), "new")
	if unchanged(inputs) {
		t.Fatal("collector missed directory addition")
	}
	c = NewCollector(module, realTemp(t))
	c.Observe(log, module, module, nil, 0, false, 0, "PASS", true, true)
	inputs, reason = c.Snapshot()
	if reason != "" {
		t.Fatal(reason)
	}
	if err := os.Remove(filepath.Join(original, "added")); err != nil {
		t.Fatal(err)
	}
	if unchanged(inputs) {
		t.Fatal("collector missed directory deletion")
	}
	// Changing only a child's directory metadata is also an input change.
	if err := os.Mkdir(filepath.Join(original, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	in := input(t, "open", original)
	info, err := os.Stat(filepath.Join(original, "child"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(original, "child"), info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if unchanged([]Input{in}) {
		t.Fatal("child directory metadata was normalized away")
	}
}

func TestCollectorSymlinkTargetAndCopyMetadataMismatch(t *testing.T) {
	root := realTemp(t)
	put(t, filepath.Join(root, "one"), "same")
	put(t, filepath.Join(root, "two"), "same")
	link := filepath.Join(root, "link")
	if err := os.Symlink("one", link); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "log")
	put(t, log, "# test log\nstat link\n")
	c := NewCollector(root, realTemp(t))
	c.Observe(log, root, root, nil, 0, false, 0, "PASS", true, true)
	inputs, reason := c.Snapshot()
	if reason != "" {
		t.Fatal(reason)
	}
	if !unchanged(inputs) {
		t.Fatal("stable symlink did not match")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("two", link); err != nil {
		t.Fatal(err)
	}
	if unchanged(inputs) {
		t.Fatal("collector missed target change")
	}
	module, clone := realTemp(t), realTemp(t)
	if err := os.Mkdir(filepath.Join(module, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(clone, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(module, "dir"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(clone, "dir"), info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	put(t, log, "# test log\nopen dir\n")
	c = NewCollector(module, realTemp(t))
	c.Observe(log, clone, clone, nil, 0, false, 0, "PASS", true, true)
	if _, reason := c.Snapshot(); reason == "" {
		t.Fatal("copy directory metadata mismatch was silently normalized")
	}
}

func TestOrderedChdirAndPhysicalSymlinkWorkingDirectory(t *testing.T) {
	root := realTemp(t)
	put(t, filepath.Join(root, "one", "data"), "one")
	put(t, filepath.Join(root, "two", "data"), "two")
	if err := os.Symlink("one", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "log")
	put(t, log, "# test log\nchdir link\nopen data\nchdir ../two\nopen data\n")
	c := NewCollector(root, realTemp(t))
	c.Observe(log, root, root, nil, 0, false, 0, "PASS", true, true)
	inputs, reason := c.Snapshot()
	if reason != "" {
		t.Fatal(reason)
	}
	if !unchanged(inputs) {
		t.Fatal("ordered inputs do not match")
	}
	seenOne, seenTwo := false, false
	for _, in := range inputs {
		if in.Op == "open" && in.Path == filepath.Join(root, "one", "data") {
			seenOne = true
		}
		if in.Op == "open" && in.Path == filepath.Join(root, "two", "data") {
			seenTwo = true
		}
	}
	if !seenOne || !seenTwo {
		t.Fatal("relative opens were resolved against the wrong working directory", inputs)
	}
	put(t, filepath.Join(root, "two", "data"), "changed")
	if unchanged(inputs) {
		t.Fatal("later chdir input was omitted")
	}
	put(t, log, "# test log\nopen link/../data\n")
	c = NewCollector(root, realTemp(t))
	c.Observe(log, root, root, nil, 0, false, 0, "PASS", true, true)
	if _, reason := c.Snapshot(); reason == "" {
		t.Fatal("ambiguous symlink traversal was cleaned into a different input")
	}
}

func TestImplicitGODEBUGAndFixedMutationEnvironmentRole(t *testing.T) {
	root := realTemp(t)
	log := filepath.Join(t.TempDir(), "log")
	put(t, log, "# test log\ngetenv GOKAIJU_MUTANT\n")
	c := NewCollector(root, realTemp(t))
	c.Observe(log, root, root, []string{"GODEBUG=initial", "GOKAIJU_MUTANT=4"}, 4, false, 1, "FAIL", true, true)
	inputs, reason := c.Snapshot()
	if reason != "" {
		t.Fatal(reason)
	}
	seenRole := false
	environ := func(active int, plain bool) []string {
		if active == 4 && !plain {
			seenRole = true
			return []string{"GODEBUG=initial", "GOKAIJU_MUTANT=4"}
		}
		return []string{"GODEBUG=initial", "GOKAIJU_MUTANT=0"}
	}
	if !Match(inputs, environ) || !seenRole {
		t.Fatal("fixed mutation role was not reproduced")
	}
	if Match(inputs, func(int, bool) []string { return []string{"GODEBUG=changed", "GOKAIJU_MUTANT=4"} }) {
		t.Fatal("implicit GODEBUG change missed")
	}
}
