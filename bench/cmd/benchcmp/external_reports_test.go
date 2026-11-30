package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func externalFixture(t *testing.T, src string) string {
	t.Helper()
	root := t.TempDir()
	write(t, root, "go.mod", "module example.com/externalfixture\n\ngo 1.25.0\n")
	write(t, root, "a.go", src)
	return root
}

func externalPosition(t *testing.T, src, fragment string) (int, int) {
	t.Helper()
	offset := strings.Index(src, fragment)
	if offset < 0 {
		t.Fatalf("source missing %q", fragment)
	}
	return strings.Count(src[:offset], "\n") + 1, offset - strings.LastIndex(src[:offset], "\n")
}

func externalGomuRow(t *testing.T, src, fragment, original, mutated, typ, status string) map[string]any {
	t.Helper()
	line, col := externalPosition(t, src, fragment)
	return map[string]any{"mutant": map[string]any{"id": "native-id", "filePath": "a.go", "line": line, "column": col, "type": typ, "original": original, "mutated": mutated}, "status": status}
}

func externalNativeFile(t *testing.T, dir, name string, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return write(t, dir, name, string(data))
}

func externalNormalizeFixture(t *testing.T, tool, root, raw, pkg, log string) (mutantSet, externalMeta, int, string) {
	t.Helper()
	outDir := t.TempDir()
	out, metaPath := filepath.Join(outDir, "normalized.json"), filepath.Join(outDir, "meta.json")
	args := []string{"external-normalize", "-tool", tool, "-raw", raw, "-dir", root, "-pkg", pkg, "-out", out, "-meta", metaPath}
	if log != "" {
		args = append(args, "-log", log)
	}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, newGoTest)
	set, err := loadSet(out, pkg)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var meta externalMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	return set, meta, code, stderr.String()
}

func TestExternalGomuExactReplacementAndStatuses(t *testing.T) {
	src := "package p\nfunc f(a, b int) int { return a + b }\n"
	root := externalFixture(t, src)
	rows := []any{
		externalGomuRow(t, src, "a + b", "+", "-", "arithmetic_binary", "KILLED"),
		externalGomuRow(t, src, "a + b", "+", "-", "arithmetic_binary", "SURVIVED"),
		externalGomuRow(t, src, "a + b", "+", "*", "arithmetic_binary", "KILLED"),
		externalGomuRow(t, src, "a + b", "-", "+", "arithmetic_binary", "KILLED"),
		externalGomuRow(t, src, "a + b", "+", "-", "arithmetic_binary", "ERROR"),
		externalGomuRow(t, src, "a + b", "+", "-", "arithmetic_binary", "NEW_UNKNOWN_STATUS"),
	}
	raw := externalNativeFile(t, t.TempDir(), "mutation-report.json", map[string]any{"totalMutants": len(rows), "results": rows})
	set, meta, code, stderr := externalNormalizeFixture(t, "gomu", root, raw, ".", "")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if meta.Mapped != 4 || meta.Unmapped != 2 || meta.NativeRecords != len(rows) {
		t.Fatalf("counts: %+v", meta)
	}
	line, col := externalPosition(t, src, "+")
	k := key{"a.go", line, col, "ARITHMETIC_BASE"}
	if len(set.Status) != 1 || set.Status[k] != conflict || set.Dups != 3 {
		t.Fatalf("duplicates were lost or incorrectly mapped: %+v", set)
	}
	if meta.Entries[4].Status != "ERROR" || meta.Entries[5].Status != "UNKNOWN" {
		t.Fatalf("error/unknown promoted to killed: %+v", meta.Entries)
	}
	for _, i := range []int{2, 3} {
		if meta.Entries[i].Reason == "" || len(meta.Entries[i].Raw) == 0 {
			t.Fatalf("missing full unmapped evidence: %+v", meta.Entries[i])
		}
	}
}

func TestExternalGomuAmbiguousNodeAndInvalidEncodings(t *testing.T) {
	src := "package p\nfunc f(a, b, c int) int { return a + b + c }\n"
	root := externalFixture(t, src)
	rows := []any{
		externalGomuRow(t, src, "a + b", "+", "-", "arithmetic_binary", "KILLED"),
		externalGomuRow(t, src, "+", "+", "-", "arithmetic_binary", "KILLED"),
		externalGomuRow(t, src, "a + b", "+", "- /* extra */", "arithmetic_binary", "KILLED"),
		externalGomuRow(t, src, "a + b", "+", "-", "statement_removal", "KILLED"),
	}
	raw := externalNativeFile(t, t.TempDir(), "mutation-report.json", map[string]any{"totalMutants": len(rows), "results": rows})
	set, meta, code, stderr := externalNormalizeFixture(t, "gomu", root, raw, ".", "")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(set.Status) != 0 || meta.Unmapped != len(rows) {
		t.Fatalf("uncertain mapping leaked into canonical identities: %+v %+v", set, meta)
	}
	if !strings.Contains(meta.Entries[0].Reason, "ambiguous") {
		t.Fatalf("ambiguous node reason: %+v", meta.Entries[0])
	}
}

func TestExternalGomuFiveFamilyLocations(t *testing.T) {
	src := "package p\nfunc f(a, b int) int { if a < b { a++ }; return -a }\n"
	root := externalFixture(t, src)
	rows := []any{
		externalGomuRow(t, src, "a < b", "<", "<=", "conditional_binary", "TIMED_OUT"),
		externalGomuRow(t, src, "a < b", "<", ">=", "conditional_binary", "NOT_VIABLE"),
		externalGomuRow(t, src, "a++", "++", "--", "arithmetic_incdec", "SURVIVED"),
		externalGomuRow(t, src, "-a", "-", "+", "invert_negatives", "KILLED"),
	}
	raw := externalNativeFile(t, t.TempDir(), "mutation-report.json", map[string]any{"totalMutants": len(rows), "results": rows})
	set, meta, code, stderr := externalNormalizeFixture(t, "gomu", root, raw, ".", "")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(set.Status) != 4 || meta.Mapped != 4 {
		t.Fatalf("families not resolved: %+v %+v", set, meta)
	}
	want := map[string]string{"CONDITIONALS_BOUNDARY": timedOut, "CONDITIONALS_NEGATION": notViable, "INCREMENT_DECREMENT": "LIVED", "INVERT_NEGATIVES": "KILLED"}
	for k, status := range set.Status {
		if status != want[k.Type] {
			t.Errorf("%s = %s", k, status)
		}
	}
}

func TestExternalAvitoMultiReplacementAndNativeTotals(t *testing.T) {
	src := "package p\nfunc f(a, b int) int { return a + b * 2 }\n"
	root := externalFixture(t, src)
	row := func(mutated string) any {
		return map[string]any{"mutator": map[string]any{"mutatorName": "not-used-for-equivalence", "originalFilePath": filepath.Join(os.TempDir(), "go-mutesting-fixture") + "/" + root + "/a.go.original", "originalStartLine": 1, "originalSourceCode": src, "mutatedSourceCode": mutated}, "diff": "native diff evidence"}
	}
	rows := []any{
		row(strings.Replace(src, "+", "-", 1)),
		row(strings.ReplaceAll(strings.Replace(src, "+", "-", 1), "*", "/")),
		row(strings.Replace(src, "+", "*", 1)),
	}
	raw := externalNativeFile(t, t.TempDir(), "report.json", map[string]any{"stats": map[string]int{"totalMutantsCount": 4, "killedCount": 3, "skippedCount": 1}, "killed": rows})
	set, meta, code, stderr := externalNormalizeFixture(t, "avito", root, raw, ".", "")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(set.Status) != 1 || meta.Mapped != 1 || meta.Unmapped != 2 {
		t.Fatalf("wrong transformation mapping: %+v %+v", set, meta)
	}
	if meta.NativeTotal != 4 || meta.NativeRecords != 3 || meta.NativeTotalDiscrepancy != 1 || meta.NativeStatuses["SKIPPED"] != 1 {
		t.Fatalf("native omission hidden: %+v", meta)
	}
	if !strings.Contains(meta.Entries[1].Reason, "multiple tokens") || !bytes.Contains(meta.Entries[1].Raw, []byte("native diff evidence")) {
		t.Fatalf("unmapped evidence missing: %+v", meta.Entries[1])
	}
}

func TestExternalSourcePathRoots(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "package p\nvar x = 1 + 2\n"
	write(t, filepath.Join(root, "internal", "p"), "a.go", src)
	write(t, root, "unrelated.go", "package root\n")
	sources, err := loadExternalSources(root, "./internal/p")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tool string
		ok         bool
	}{
		{"a.go", "gomu", true},
		{"internal/p/a.go", "gomu", true},
		{filepath.Join(root, "internal", "p", "a.go"), "gomu", true},
		{filepath.Join(os.TempDir(), "go-mutesting-test") + "/" + root + "/internal/p/a.go.original", "avito", true},
		{filepath.Join(os.TempDir(), "go-mutesting-test", "internal", "p", "a.go.original"), "avito", true},
		{"../internal/p/a.go", "gomu", false},
		{filepath.Join(root, "..") + "/outside/a.go", "gomu", false},
		{"/unrelated/a.go", "gomu", false},
		{"C:\\outside\\a.go", "gomu", false},
		{"unrelated.go", "gomu", false},
		{"internal/p/other/a.go", "gomu", false},
	} {
		got, err := sources.sourcePath(tc.name, tc.tool)
		if tc.ok && (err != nil || got != "internal/p/a.go") {
			t.Errorf("%q: %q, %v", tc.name, got, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("unsafe/irrelevant source %q mapped to %q", tc.name, got)
		}
	}
}

func TestExternalRejectsChangedOriginalAndDirectives(t *testing.T) {
	src := "//go:build linux\n\npackage p\nvar x = 1 + 2\n"
	for _, tc := range []struct{ original, mutated string }{
		{strings.Replace(src, "1 +", "3 +", 1), strings.Replace(src, "+", "-", 1)},
		{src, strings.Replace(strings.Replace(src, "+", "-", 1), "linux", "darwin", 1)},
		{src, src},
	} {
		if _, err := exactExternalMutation("a.go", []byte(src), []byte(tc.original), []byte(tc.mutated)); err == nil {
			t.Fatalf("accepted uncertain transformation: %+v", tc)
		}
	}
}

func TestExternalOozeNativeVerdictsAndObservedEvidence(t *testing.T) {
	src := "package p\nvar x = 1 + 2\n"
	root := externalFixture(t, src)
	raw := t.TempDir()
	for i, observed := range []string{"KILLED", notViable, timedOut, "ERROR"} {
		record := externalTestRecord{Complete: true, Package: ".", NativeStatus: "KILLED", ObservedStatus: observed, ExitCode: 1, Changes: []externalSourceChange{{File: "a.go", Original: src, Mutated: strings.Replace(src, "+", "-", 1), OriginalPresent: true, MutatedPresent: true}}, Errors: []string{}}
		externalNativeFile(t, raw, "execution-"+string(rune('a'+i))+".json", record)
	}
	log := write(t, t.TempDir(), "native.log", "    ┃ • \x1b[1mTotal\x1b[0m:        4                    ┃\n    ┃ • Killed:       4                    ┃\n    ┃ • Survived:     0                    ┃\n--- PASS: TestMutation/native/subtest (0.00s)\n")
	set, meta, code, stderr := externalNormalizeFixture(t, "ooze", root, raw, ".", log)
	if code != 2 || len(meta.Errors) == 0 {
		t.Fatalf("observer error did not fail normalization: exit %d: %s errors=%v", code, stderr, meta.Errors)
	}
	if meta.Mapped != 4 || meta.NativeStatuses["KILLED"] != 4 || meta.NativeTotal != 4 {
		t.Fatalf("native counts: %+v", meta)
	}
	if len(set.Status) != 1 || set.Dups != 3 {
		t.Fatalf("execution identities lost: %+v", set)
	}
	if meta.Entries[1].Status != "KILLED" || meta.Entries[1].ObservedStatus != notViable || meta.Entries[2].Status != "KILLED" || meta.Entries[2].ObservedStatus != timedOut {
		t.Fatalf("native compile/timeout verdict silently rewritten: %+v", meta.Entries)
	}
	if meta.Entries[3].Status != "ERROR" {
		t.Fatalf("observer error promoted to kill: %+v", meta.Entries[3])
	}
}

func TestExternalOozeUnmappedExecutionsAndMissingSummary(t *testing.T) {
	src := "package p\nvar x = 1 + 2\n"
	root := externalFixture(t, src)
	raw := t.TempDir()
	for i, changes := range [][]externalSourceChange{
		{},
		{{File: "a.go", Original: src, Mutated: strings.Replace(src, "+", "-", 1)}, {File: "other.go", Original: src, Mutated: src}},
	} {
		externalNativeFile(t, raw, "execution-"+string(rune('a'+i))+".json", externalTestRecord{Complete: true, Package: ".", NativeStatus: "SURVIVED", ObservedStatus: "LIVED", Changes: changes})
	}
	log := write(t, t.TempDir(), "native.log", "--- PASS: TestMutation/native/subtest (0.00s)\nPASS\n")
	set, meta, code, _ := externalNormalizeFixture(t, "ooze", root, raw, ".", log)
	if code != 2 || len(set.Status) != 0 || meta.Unmapped != 2 || len(meta.Errors) == 0 {
		t.Fatalf("subtest PASS mistaken for native result: exit=%d %+v %+v", code, set, meta)
	}
	for _, entry := range meta.Entries {
		if entry.Reason == "" || len(entry.Raw) == 0 {
			t.Fatalf("missing unmapped execution evidence: %+v", entry)
		}
	}
}

func TestExternalMalformedNativeReportRetainsFailure(t *testing.T) {
	root := externalFixture(t, "package p\nvar x = 1 + 2\n")
	raw := write(t, t.TempDir(), "report.json", `{"results":[]}`)
	set, meta, code, stderr := externalNormalizeFixture(t, "gomu", root, raw, ".", "")
	if code != 2 || len(set.Status) != 0 || len(meta.Errors) != 1 || !strings.Contains(stderr, "missing totalMutants") {
		t.Fatalf("malformed report accepted: exit=%d stderr=%s %+v %+v", code, stderr, set, meta)
	}
}

func TestExternalTestRunsRealGoTestAndPreservesEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, testSource, mutated, observed string
		exit                                int
	}{
		{"survived", "package p\nimport \"testing\"\nfunc TestF(t *testing.T) {}\n", "package p\nvar x = 1 - 2\n", "LIVED", 0},
		{"killed", "package p\nimport \"testing\"\nfunc TestF(t *testing.T) { if x != 3 { t.Fatal(\"mutation detected\") } }\n", "package p\nvar x = 1 - 2\n", "KILLED", 1},
		{"build", "package p\nimport \"testing\"\nfunc TestF(t *testing.T) {}\n", "package p\nvar x = 1 / 0\n", notViable, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := "package p\nvar x = 1 + 2\n"
			baseline := externalFixture(t, original)
			mutated := externalFixture(t, tc.mutated)
			write(t, mutated, "a_test.go", tc.testSource)
			for _, name := range []string{"b.go", "doc.go"} {
				write(t, baseline, name, "package p\n")
				if err := os.Symlink(filepath.Join(baseline, name), filepath.Join(mutated, name)); err != nil {
					t.Fatal(err)
				}
			}
			out := t.TempDir()
			t.Chdir(mutated)
			var stdout, stderr bytes.Buffer
			code := run([]string{"external-test", "-baseline", baseline, "-pkg", ".", "-out", out, "-timeout", "10s"}, &stdout, &stderr, newGoTest)
			if code != tc.exit {
				t.Fatalf("exit %d, want %d; output=%s %s", code, tc.exit, stdout.String(), stderr.String())
			}
			files, err := filepath.Glob(filepath.Join(out, "execution-*.json"))
			if err != nil || len(files) != 1 {
				t.Fatalf("records=%v err=%v", files, err)
			}
			data, err := os.ReadFile(files[0])
			if err != nil {
				t.Fatal(err)
			}
			var record externalTestRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			if !record.Complete || !record.ProcessStarted || !record.CleanupGroupGone || record.ExitCode != tc.exit || record.ObservedStatus != tc.observed || record.Elapsed <= 0 {
				t.Fatalf("bad execution evidence: %+v", record)
			}
			if len(record.Changes) != 1 || record.Changes[0].Original != original || record.Changes[0].Mutated != tc.mutated {
				t.Fatalf("raw source delta missing: %+v", record.Changes)
			}
			for _, pair := range []struct{ path, text string }{{record.StdoutPath, stdout.String()}, {record.StderrPath, stderr.String()}} {
				output, err := os.ReadFile(pair.path)
				if err != nil || string(output) != pair.text {
					t.Fatalf("raw output not preserved: path=%s err=%v", pair.path, err)
				}
			}
			if strings.Join(record.Command, " ") != "go test -count=1 -failfast -timeout 10s ." {
				t.Fatalf("wrong command: %v", record.Command)
			}
			unchanged, err := os.ReadFile(filepath.Join(baseline, "a.go"))
			if err != nil || string(unchanged) != original {
				t.Fatalf("baseline modified: %q %v", unchanged, err)
			}
		})
	}
}

// The shim is limited to this process-semantics regression. The separate
// TestExternalTestRunsRealGoTestAndPreservesEvidence exercises actual go test.
func TestExternalTestPreservesSignalTermination(t *testing.T) {
	baseline := externalFixture(t, "package p\nvar x = 1 + 2\n")
	mutated := externalFixture(t, "package p\nvar x = 1 - 2\n")
	out, bin := t.TempDir(), t.TempDir()
	shim := write(t, bin, "go", "#!/bin/sh\nkill -TERM $$\n")
	if err := os.Chmod(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestExternalSignalPropagationHelper$")
	cmd.Dir = mutated
	cmd.Env = append(os.Environ(), "BENCHCMP_SIGNAL_HELPER=1", "BENCHCMP_SIGNAL_BASELINE="+baseline, "BENCHCMP_SIGNAL_OUT="+out, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("wrapper did not fail by signal: err=%v output=%s", err, output)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("wrapper exit=%v, want SIGTERM; output=%s", exitErr.Sys(), output)
	}
	files, err := filepath.Glob(filepath.Join(out, "execution-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("records=%v err=%v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var record externalTestRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if !record.Complete || !record.CleanupGroupGone || record.SignalNumber != int(syscall.SIGTERM) {
		t.Fatalf("signal delivered before evidence/cleanup: %+v", record)
	}
	for _, reason := range record.Errors {
		if strings.Contains(reason, "signal propagation failed") {
			t.Fatalf("signal numeric fallback used: %+v", record)
		}
	}
}

func TestExternalSignalPropagationHelper(t *testing.T) {
	if os.Getenv("BENCHCMP_SIGNAL_HELPER") != "1" {
		return
	}
	code := run([]string{"external-test", "-baseline", os.Getenv("BENCHCMP_SIGNAL_BASELINE"), "-pkg", ".", "-out", os.Getenv("BENCHCMP_SIGNAL_OUT"), "-timeout", "10s"}, os.Stdout, os.Stderr, newGoTest)
	os.Exit(code)
}

func TestExternalEquivalentPrintedSource(t *testing.T) {
	src := "package p; var x = 1 + 2\n"
	printed := "package p\n\nvar x = 1 - 2\n"
	k, err := exactExternalMutation("a.go", []byte(src), []byte(src), []byte(printed))
	if err != nil {
		t.Fatal(err)
	}
	line, col := externalPosition(t, src, "+")
	if k != (key{"a.go", line, col, "ARITHMETIC_BASE"}) {
		t.Fatalf("printed mutation identity=%+v", k)
	}
}

func TestExternalAvitoFormatterBuildConstraints(t *testing.T) {
	original := "// +build !js\n\npackage p\n\nvar x = 1 + 2*3\n"
	root := externalFixture(t, original)
	formatted := "//go:build !js\n// +build !js\n\npackage p\n\nvar x = 1 - 2*3\n"
	var rows []any
	for _, mutated := range []string{
		formatted,
		strings.ReplaceAll(formatted, "!js", "js"),
		strings.Replace(formatted, "// +build !js", "// +build js", 1),
		strings.Replace(formatted, "2*3", "2/3", 1),
	} {
		rows = append(rows, map[string]any{"mutator": map[string]any{
			"mutatorName": "arithmetic/base", "originalFilePath": filepath.Join(root, "a.go"),
			"originalSourceCode": original, "mutatedSourceCode": mutated,
		}})
	}
	raw := externalNativeFile(t, t.TempDir(), "report.json", map[string]any{
		"stats": map[string]int{"totalMutantsCount": len(rows), "killedCount": len(rows)}, "killed": rows,
	})
	set, meta, code, stderr := externalNormalizeFixture(t, "avito", root, raw, ".", "")
	if code != 0 || meta.Mapped != 1 || meta.Unmapped != 3 {
		t.Fatalf("formatter equivalence or changed-constraint rejection: exit=%d stderr=%s meta=%+v", code, stderr, meta)
	}
	line, column := externalPosition(t, original, " + ")
	k := key{"a.go", line, column + 1, "ARITHMETIC_BASE"}
	if len(set.Status) != 1 || set.Status[k] != "KILLED" {
		t.Fatalf("formatter moved original coordinates: want=%+v set=%+v", k, set)
	}
	for _, entry := range meta.Entries[1:] {
		if entry.Key != nil || entry.Reason == "" || len(entry.Raw) == 0 {
			t.Fatalf("genuine change lost unmapped evidence: %+v", entry)
		}
	}
	directive := "//go:generate echo original\npackage p\nvar x = 1 + 2\n"
	changedDirective := strings.Replace(strings.Replace(directive, "echo original", "echo changed", 1), "+", "-", 1)
	if _, err := exactExternalMutation("a.go", []byte(directive), []byte(directive), []byte(changedDirective)); err == nil {
		t.Fatal("changed non-build directive accepted")
	}
}

func TestExternalOozeApprovesOnlyMatchingBaselineSymlinks(t *testing.T) {
	for _, target := range []string{"matching", "other-baseline-file", "outside", "unapproved-name", "changed-baseline"} {
		t.Run(target, func(t *testing.T) {
			original := "package p\nvar x = 1 + 2\n"
			baselineRoot := externalFixture(t, original)
			write(t, baselineRoot, "b.go", "package p\n")
			write(t, baselineRoot, "c.go", "package p\n")
			baseline, err := loadExternalSources(baselineRoot, ".")
			if err != nil {
				t.Fatal(err)
			}
			current := externalFixture(t, strings.Replace(original, "+", "-", 1))
			linkName := "b.go"
			linkTarget := filepath.Join(baselineRoot, "b.go")
			switch target {
			case "other-baseline-file":
				linkTarget = filepath.Join(baselineRoot, "c.go")
			case "outside":
				linkTarget = write(t, t.TempDir(), "b.go", "package p\n")
			case "unapproved-name":
				linkName = "unexpected.go"
			case "changed-baseline":
				write(t, baselineRoot, "b.go", "package p\nvar changed = true\n")
			}
			if err := os.Symlink(linkTarget, filepath.Join(current, linkName)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(baselineRoot, "c.go"), filepath.Join(current, "c.go")); err != nil {
				t.Fatal(err)
			}
			if _, err := loadExternalSources(current, "."); err == nil {
				t.Fatal("strict baseline loader followed a symlink")
			}
			changes, err := observeExternalChanges(baseline, current, ".")
			if target != "matching" {
				if err == nil {
					t.Fatalf("unexpected symlink accepted: %s changes=%+v", target, changes)
				}
				return
			}
			if err != nil || len(changes) != 1 || changes[0].File != "a.go" || changes[0].Key == nil {
				t.Fatalf("unchanged baseline symlinks broke source observation: changes=%+v err=%v", changes, err)
			}
		})
	}
}

func TestExternalOozeEvidenceFailuresPreserveOtherRows(t *testing.T) {
	original := "package p\nvar x = 1 + 2\n"
	root := externalFixture(t, original)
	change := externalSourceChange{File: "a.go", Original: original, Mutated: strings.Replace(original, "+", "-", 1), OriginalPresent: true, MutatedPresent: true}
	unsupported := change
	unsupported.Mutated = strings.Replace(original, "+", "*", 1)
	raw := t.TempDir()
	for i, record := range []externalTestRecord{
		{Complete: true, Package: ".", NativeStatus: "KILLED", ObservedStatus: "KILLED", Changes: []externalSourceChange{change}},
		{Complete: true, Package: ".", NativeStatus: "SURVIVED", ObservedStatus: "LIVED", Changes: []externalSourceChange{unsupported}},
		{Complete: true, Package: ".", NativeStatus: "SURVIVED", ObservedStatus: "LIVED", Errors: []string{"source observation failed"}},
		{Complete: false, Package: ".", NativeStatus: "UNKNOWN"},
	} {
		externalNativeFile(t, raw, "execution-"+string(rune('a'+i))+".json", record)
	}
	write(t, raw, "execution-e.json", `{"complete":`)
	log := write(t, t.TempDir(), "native.log", "┃ • Total: 5\n┃ • Killed: 1\n┃ • Survived: 4\n")
	set, meta, code, stderr := externalNormalizeFixture(t, "ooze", root, raw, ".", log)
	if code != 2 || len(meta.Errors) < 3 || len(set.Status) != 1 || meta.Mapped != 1 || meta.Unmapped != 4 || meta.NativeTotal != 5 {
		t.Fatalf("evidence acquisition failure hidden or valid rows lost: exit=%d stderr=%s set=%+v meta=%+v", code, stderr, set, meta)
	}
	if meta.Entries[1].Reason == "" || meta.Entries[2].Reason == "" || meta.Entries[4].Reason == "" {
		t.Fatalf("failure reasons missing: %+v", meta.Entries)
	}
	ordinary := t.TempDir()
	externalNativeFile(t, ordinary, "execution-a.json", externalTestRecord{Complete: true, Package: ".", NativeStatus: "SURVIVED", ObservedStatus: "LIVED", Changes: []externalSourceChange{unsupported}})
	_, unsupportedMeta, unsupportedCode, unsupportedStderr := externalNormalizeFixture(t, "ooze", root, ordinary, ".", "")
	if unsupportedCode != 0 || len(unsupportedMeta.Errors) != 0 || unsupportedMeta.Unmapped != 1 {
		t.Fatalf("unsupported native operator treated as observer failure: exit=%d stderr=%s meta=%+v", unsupportedCode, unsupportedStderr, unsupportedMeta)
	}
}
