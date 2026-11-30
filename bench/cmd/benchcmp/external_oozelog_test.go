package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oozeLogSrc has a printf verb in a context line of the first hunk, which
// Ooze's logging rewrites to %!d(MISSING).
const oozeLogSrc = "package p\n\nvar format = \"n=%d\"\n\nfunc f(a, b int) bool {\n\treturn a < b\n}\n\nfunc g(a, b int) int {\n\treturn a + b\n}\n\nfunc h(a, b int) int {\n\treturn a * b\n}\n"

const (
	oozeLogHunkBoundary   = "@@ -3,7 +3,7 @@\n var format = \"n=%!d(MISSING)\"\n \n func f(a, b int) bool {\n-\treturn a < b\n+\treturn a <= b\n }\n \n func g(a, b int) int {\n"
	oozeLogHunkArithmetic = "@@ -7,7 +7,7 @@\n }\n \n func g(a, b int) int {\n-\treturn a + b\n+\treturn a - b\n }\n \n func h(a, b int) int {\n"
)

func oozeLogBlockText(file, virus, hunks string) string {
	var b strings.Builder
	b.WriteString("┏━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━╍┅\n")
	b.WriteString("┃ 🧬 \x1b[1;31mMutant survived:\x1b[0m " + file + " → " + virus + "\n")
	b.WriteString("┠┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄\n")
	diff := "--- " + file + " (original)\n+++ " + file + " (mutated with '" + virus + "')\n" + hunks
	for _, line := range strings.Split(diff, "\n") { // the final "" is Ooze's trailing newline
		colored := line
		switch {
		case strings.HasPrefix(line, "-"):
			colored = "\x1b[1;31m" + line + "\x1b[0m"
		case strings.HasPrefix(line, "+"):
			colored = "\x1b[32m" + line + "\x1b[0m"
		}
		b.WriteString("┃ " + colored + "\n")
	}
	b.WriteString("┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━╍┅\n")
	return b.String()
}

func oozeLogText(total, killed, survived int, blocks ...string) string {
	return "┃ Releasing Ooze…\n" + strings.Join(blocks, "") +
		"┏━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┓\n" +
		fmt.Sprintf("┃ • \x1b[1mTotal\x1b[0m: %8d                    ┃\n", total) +
		fmt.Sprintf("┃ • \x1b[1mKilled\x1b[0m: %7d                    ┃\n", killed) +
		fmt.Sprintf("┃ • \x1b[1mSurvived\x1b[0m: %5d                    ┃\n", survived) +
		"┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┛\nPASS\n"
}

func oozeLogGenerated(t *testing.T, dir string, keys ...key) string {
	t.Helper()
	var report jsonReport
	for _, k := range keys {
		report.Files = append(report.Files, struct {
			FileName  string `json:"file_name"`
			Mutations []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Line   int    `json:"line"`
				Column int    `json:"column"`
			} `json:"mutations"`
		}{FileName: k.File, Mutations: []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		}{{k.Type, "KILLED", k.Line, k.Column}}})
	}
	return externalNativeFile(t, dir, "generated.json", report)
}

func oozeLogRun(t *testing.T, args ...string) (mutantSet, externalMeta, int, string) {
	t.Helper()
	outDir := t.TempDir()
	out, metaPath := filepath.Join(outDir, "normalized.json"), filepath.Join(outDir, "meta.json")
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"external-normalize", "-out", out, "-meta", metaPath}, args...), &stdout, &stderr, newGoTest)
	var meta externalMeta
	var set mutantSet
	if _, err := os.Stat(out); err == nil {
		set, err = loadSet(out, ".")
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatal(err)
		}
	}
	return set, meta, code, stderr.String()
}

type oozeLogCase struct {
	root, log, generated string
	boundary, negation   key
	arithmetic, multiply key
}

func newOozeLogCase(t *testing.T, log string) oozeLogCase {
	t.Helper()
	root := externalFixture(t, oozeLogSrc)
	line, col := externalPosition(t, oozeLogSrc, "< b")
	aline, acol := externalPosition(t, oozeLogSrc, "+ b")
	mline, mcol := externalPosition(t, oozeLogSrc, "* b")
	c := oozeLogCase{
		root:       root,
		boundary:   key{"a.go", line, col, "CONDITIONALS_BOUNDARY"},
		negation:   key{"a.go", line, col, "CONDITIONALS_NEGATION"},
		arithmetic: key{"a.go", aline, acol, "ARITHMETIC_BASE"},
		multiply:   key{"a.go", mline, mcol, "ARITHMETIC_BASE"},
	}
	dir := t.TempDir()
	c.generated = oozeLogGenerated(t, dir, c.boundary, c.negation, c.arithmetic, c.multiply)
	c.log = write(t, dir, "native.log", log)
	return c
}

func (c oozeLogCase) args() []string {
	return []string{"-tool", "ooze-log", "-raw", c.log, "-dir", c.root, "-pkg", ".", "-generated", c.generated}
}

func TestOozeLogMapsSurvivorsAndInfersKilled(t *testing.T) {
	c := newOozeLogCase(t, oozeLogText(4, 2, 2,
		oozeLogBlockText("a.go", "Comparison", oozeLogHunkBoundary),
		oozeLogBlockText("a.go", "Arithmetic", oozeLogHunkArithmetic)))
	set, meta, code, stderr := oozeLogRun(t, c.args()...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	want := map[key]string{c.boundary: "LIVED", c.arithmetic: "LIVED", c.negation: "KILLED", c.multiply: "KILLED"}
	if len(set.Status) != len(want) || set.Dups != 0 {
		t.Fatalf("set=%+v", set)
	}
	for k, status := range want {
		if set.Status[k] != status {
			t.Fatalf("%s=%s, want %s (set %+v)", k, set.Status[k], status, set.Status)
		}
	}
	if meta.NativeTotal != 4 || meta.NativeRecords != 4 || meta.NativeTotalDiscrepancy != 0 || meta.Mapped != 4 || meta.Unmapped != 0 {
		t.Fatalf("counts: %+v", meta)
	}
	if meta.NativeStatuses["KILLED"] != 2 || meta.NativeStatuses["SURVIVED"] != 2 {
		t.Fatalf("native statuses must be the log's: %+v", meta.NativeStatuses)
	}
	if meta.Generated == nil || meta.Generated.Identities != 4 || meta.Generated.KilledInferred != 2 || len(meta.Generated.SHA256) != 64 || meta.Generated.Path != c.generated {
		t.Fatalf("inference not recorded: %+v", meta.Generated)
	}
	if !strings.Contains(strings.Join(meta.Limitations, "\n"), "KILLED identities are inferred") {
		t.Fatalf("inference not stated in limitations: %v", meta.Limitations)
	}
	var survivors, inferred int
	for _, entry := range meta.Entries {
		switch entry.NativeStatus {
		case "SURVIVED":
			survivors++
			if entry.Status != "LIVED" || entry.Key == nil || !strings.HasPrefix(entry.ID, "survivor[") || len(entry.Raw) < 10 {
				t.Fatalf("survivor row: %+v", entry)
			}
		case "KILLED (inferred)":
			inferred++
			if entry.Status != "KILLED" || (*entry.Key != c.negation && *entry.Key != c.multiply) || entry.Reason == "" {
				t.Fatalf("inferred row: %+v", entry)
			}
		default:
			t.Fatalf("unexpected row: %+v", entry)
		}
	}
	if survivors != 2 || inferred != 2 {
		t.Fatalf("survivors=%d inferred=%d", survivors, inferred)
	}
}

func TestOozeLogFormatterHunksAndLineOffsets(t *testing.T) {
	src := "// +build !js\n\npackage p\n\nvar a = 1\nvar b = 2\nvar c = 3\nvar d = 4\nvar e = 5\nvar f = 6\nvar x = 1 + 2\n"
	root := externalFixture(t, src)
	line, col := externalPosition(t, src, "+ 2")
	k := key{"a.go", line, col, "ARITHMETIC_BASE"}
	dir := t.TempDir()
	hunks := "@@ -1,3 +1,4 @@\n+//go:build !js\n // +build !js\n \n package p\n@@ -8,4 +9,4 @@\n var d = 4\n var e = 5\n var f = 6\n-var x = 1 + 2\n+var x = 1 - 2\n"
	log := write(t, dir, "native.log", oozeLogText(1, 0, 1, oozeLogBlockText("a.go", "Arithmetic", hunks)))
	set, meta, code, stderr := oozeLogRun(t, "-tool", "ooze-log", "-raw", log, "-dir", root, "-pkg", ".", "-generated", oozeLogGenerated(t, dir, k))
	if code != 0 || len(set.Status) != 1 || set.Status[k] != "LIVED" || meta.Unmapped != 0 {
		t.Fatalf("exit=%d stderr=%s set=%+v meta=%+v", code, stderr, set, meta)
	}
}

func TestOozeLogInconsistencyIsAnErrorAndWithholdsInferredKills(t *testing.T) {
	boundary := oozeLogBlockText("a.go", "Comparison", oozeLogHunkBoundary)
	arithmetic := oozeLogBlockText("a.go", "Arithmetic", oozeLogHunkArithmetic)
	for _, tc := range []struct {
		name, log, wantError string
		generated            func(c oozeLogCase) []key
	}{
		{name: "generated count differs from Total", log: oozeLogText(5, 3, 2, boundary, arithmetic), wantError: "earlier run generated 4 identities but the log's Total is 5"},
		{name: "Survived differs from printed blocks", log: oozeLogText(4, 1, 3, boundary, arithmetic), wantError: "log prints 2 survivor blocks but reports Survived 3"},
		{name: "Killed differs from generated minus survivors", log: oozeLogText(4, 3, 1, boundary, arithmetic), wantError: "generated minus mapped survivors is 2, but the log reports Killed 3"},
		{name: "Total is not Killed plus Survived", log: oozeLogText(4, 1, 2, boundary, arithmetic), wantError: "log Total 4 != Killed 1 + Survived 2"},
		{name: "survivor not generated", log: oozeLogText(3, 1, 2, boundary, arithmetic), wantError: "which the earlier Ooze run did not generate",
			generated: func(c oozeLogCase) []key { return []key{c.boundary, c.negation, c.multiply} }},
		{name: "duplicate survivors", log: oozeLogText(4, 2, 2, boundary, boundary), wantError: "both map to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newOozeLogCase(t, tc.log)
			if tc.generated != nil {
				c.generated = oozeLogGenerated(t, t.TempDir(), tc.generated(c)...)
			}
			set, meta, code, stderr := oozeLogRun(t, c.args()...)
			if code != 2 || !strings.Contains(strings.Join(meta.Errors, "\n"), tc.wantError) || !strings.Contains(stderr, tc.wantError) {
				t.Fatalf("exit=%d stderr=%s errors=%v", code, stderr, meta.Errors)
			}
			for k, status := range set.Status {
				if status == "KILLED" {
					t.Fatalf("inferred kill %s emitted although checks failed", k)
				}
			}
			if !strings.Contains(strings.Join(meta.Limitations, "\n"), "withheld") {
				t.Fatalf("withheld inference not stated: %v", meta.Limitations)
			}
		})
	}
}

func TestOozeLogUnmappableSurvivorsStayVisible(t *testing.T) {
	for _, tc := range []struct {
		name, hunk, reason string
	}{
		{"old side does not match baseline", strings.Replace(oozeLogHunkBoundary, "func f(a, b int) bool {", "func f(x, y int) bool {", 1), "does not match the baseline"},
		{"added line contains a printf verb", strings.Replace(oozeLogHunkBoundary, "+\treturn a <= b", "+\treturn a <= b // 5%d", 1), "contains '%'"},
		{"hunk counts disagree", strings.Replace(oozeLogHunkBoundary, "@@ -3,7 +3,7 @@", "@@ -3,6 +3,7 @@", 1), "old count"},
		{"hunk line number disagrees", strings.Replace(oozeLogHunkBoundary, "+3,7", "+4,7", 1), "new-side line"},
		{"mutation is not one operator change", strings.Replace(oozeLogHunkBoundary, "+\treturn a <= b", "+\treturn a <= b+1", 1), "token count"},
		{"no-newline marker", oozeLogHunkBoundary + "\\ No newline at end of file\n", "not supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newOozeLogCase(t, oozeLogText(4, 3, 1, oozeLogBlockText("a.go", "Comparison", tc.hunk)))
			set, meta, code, stderr := oozeLogRun(t, c.args()...)
			if code != 2 || meta.Unmapped != 1 || len(set.Status) != 0 {
				t.Fatalf("exit=%d stderr=%s set=%+v meta=%+v", code, stderr, set, meta)
			}
			entry := meta.Entries[0]
			if entry.Key != nil || entry.Status != "LIVED" || !strings.Contains(entry.Reason, tc.reason) || len(entry.Raw) < 10 {
				t.Fatalf("unmapped survivor not visible with its reason (want %q): %+v", tc.reason, entry)
			}
		})
	}
}

func TestOozeLogMalformedInputs(t *testing.T) {
	boundary := oozeLogBlockText("a.go", "Comparison", oozeLogHunkBoundary)
	for _, tc := range []struct{ name, log, want string }{
		{"no summary", "┃ Releasing Ooze…\n" + boundary, "exactly one Total, Killed and Survived"},
		{"duplicate summary", oozeLogText(4, 3, 1, boundary) + oozeLogText(4, 3, 1), "exactly one Total, Killed and Survived"},
		{"truncated block", strings.Replace(oozeLogText(4, 3, 1, boundary), "┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━╍┅\n", "", 1), "block ended without its closing border"},
		{"label disagrees with headers", oozeLogText(4, 3, 1, strings.Replace(boundary, "→ Comparison", "→ Arithmetic", 1)), "disagrees with its diff headers"},
		{"foreign file", oozeLogText(4, 3, 1, oozeLogBlockText("other.go", "Comparison", oozeLogHunkBoundary)), "not an immediate target-package source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newOozeLogCase(t, tc.log)
			_, meta, code, stderr := oozeLogRun(t, c.args()...)
			if code != 2 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit=%d stderr=%s meta=%+v", code, stderr, meta)
			}
		})
	}
}

func TestOozeLogRejectsStaleGeneratedIdentities(t *testing.T) {
	c := newOozeLogCase(t, oozeLogText(4, 2, 2,
		oozeLogBlockText("a.go", "Comparison", oozeLogHunkBoundary),
		oozeLogBlockText("a.go", "Arithmetic", oozeLogHunkArithmetic)))
	bogus := c.arithmetic
	bogus.Column++
	c.generated = oozeLogGenerated(t, t.TempDir(), c.boundary, c.negation, bogus, c.multiply)
	set, meta, code, stderr := oozeLogRun(t, c.args()...)
	if code != 2 || !strings.Contains(stderr, "not mutations of this baseline") || meta.Generated == nil || len(set.Status) != 2 {
		t.Fatalf("exit=%d stderr=%s meta=%+v", code, stderr, meta)
	}
}

func TestOozeLogRejectsDuplicateGeneratedIdentities(t *testing.T) {
	c := newOozeLogCase(t, oozeLogText(5, 3, 2,
		oozeLogBlockText("a.go", "Comparison", oozeLogHunkBoundary),
		oozeLogBlockText("a.go", "Arithmetic", oozeLogHunkArithmetic)))
	c.generated = oozeLogGenerated(t, t.TempDir(), c.boundary, c.boundary, c.negation, c.arithmetic, c.multiply)
	_, _, code, stderr := oozeLogRun(t, c.args()...)
	if code != 2 || !strings.Contains(stderr, "duplicate identities") {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
}

func TestOozeLogFlagValidation(t *testing.T) {
	c := newOozeLogCase(t, oozeLogText(4, 2, 2))
	for _, args := range [][]string{
		{"-tool", "ooze-log", "-raw", c.log, "-dir", c.root, "-pkg", "."},
		{"-tool", "gomu", "-raw", c.log, "-dir", c.root, "-pkg", ".", "-generated", c.generated},
	} {
		_, _, code, stderr := oozeLogRun(t, args...)
		if code != 2 || !strings.Contains(stderr, "-generated") {
			t.Fatalf("args %v: exit=%d stderr=%s", args, code, stderr)
		}
	}
}
