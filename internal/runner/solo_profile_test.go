//go:build darwin || linux

package runner

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func soloMark(kind, name string) []byte {
	return []byte("\x16" + kind + name)
}

func TestSoloProfileSplitIncludesSubtestsInBody(t *testing.T) {
	tr := &soloTrace{name: "TestA", spawn: 7}
	tr.onLine(soloMark("=== RUN   ", "TestA"))
	runAt := tr.runAt
	tr.onLine(soloMark("=== RUN   ", "TestA/sub"))
	tr.onLine(soloMark("--- PASS: ", "TestA/sub (0.01s)"))
	tr.onLine(soloMark("=== PAUSE ", "TestA"))
	tr.onLine(soloMark("=== CONT  ", "TestA"))
	if tr.sawEnd || tr.endAt != (time.Time{}) {
		t.Fatal("nested or pause lines acted as the test end")
	}
	tr.onLine(soloMark("--- PASS: ", "TestA (0.20s)"))
	if !tr.runAt.Equal(runAt) {
		t.Fatal("a later line moved the first RUN")
	}
	// Store an earlier terminal so a repeated end is a later replacement.
	// Backdate RUN so it stays before that terminal.
	runAt = time.Unix(1_000_000_000, 0)
	tr.runAt = runAt
	tr.endAt = runAt.Add(time.Second)
	stored := tr.endAt
	tr.onLine(soloMark("--- FAIL: ", "TestA (0.20s)"))
	if !tr.endAt.After(stored) || tr.endAt.IsZero() {
		t.Fatal("a repeated terminal did not replace the end")
	}

	start := runAt.Add(-40)
	elapsed := tr.endAt.Sub(start) + 15
	tr.splitProcess(start, elapsed)
	if !tr.marked {
		t.Fatal("paired events were unmarked")
	}
	if tr.before != 40 || tr.body != tr.endAt.Sub(runAt) || tr.after != 15 {
		t.Fatalf("split before=%s body=%s after=%s, want 40ns / %s / 15ns", tr.before, tr.body, tr.after, tr.endAt.Sub(runAt))
	}
	if tr.before+tr.body+tr.after != elapsed {
		t.Fatalf("before+body+after = %s, want process %s", tr.before+tr.body+tr.after, elapsed)
	}
	if tr.process != elapsed {
		t.Fatalf("process = %s, want existing elapsed %s", tr.process, elapsed)
	}
	if tr.before+tr.body+tr.after+tr.spawn == tr.process {
		t.Fatal("spawn was added into the split")
	}
}

func TestSoloProfileAbsentOrIncompleteStaysUnmarked(t *testing.T) {
	start := time.Unix(0, 0)
	elapsed := 100 * time.Nanosecond

	absent := &soloTrace{name: "TestA"}
	absent.onLine([]byte("=== RUN   TestA"))
	absent.onLine(soloMark("=== RUN   ", "TestOther"))
	absent.onLine(soloMark("--- PASS: ", "TestOther (0.00s)"))
	absent.splitProcess(start, elapsed)
	if absent.marked || absent.before != 0 || absent.body != 0 || absent.after != 0 || absent.process != elapsed {
		t.Fatalf("absent events: %+v", absent)
	}

	runOnly := &soloTrace{name: "TestA"}
	runOnly.onLine(soloMark("=== RUN   ", "TestA"))
	runOnly.onLine(soloMark("--- PASS: ", "TestA/sub (0.00s)"))
	runOnly.splitProcess(start, elapsed)
	if runOnly.marked || runOnly.sawEnd || runOnly.before != 0 || runOnly.body != 0 || runOnly.after != 0 {
		t.Fatalf("end missing: %+v", runOnly)
	}

	endOnly := &soloTrace{name: "TestA"}
	endOnly.onLine(soloMark("--- SKIP: ", "TestA (0.00s)"))
	if endOnly.sawRun || endOnly.sawEnd {
		t.Fatal("end before RUN was kept")
	}
	endOnly.splitProcess(start, elapsed)
	if endOnly.marked {
		t.Fatal("incomplete pair was marked")
	}

	outside := &soloTrace{name: "TestA", sawRun: true, sawEnd: true, runAt: start.Add(-time.Nanosecond), endAt: start.Add(10)}
	outside.splitProcess(start, elapsed)
	if outside.marked || outside.before != 0 || outside.body != 0 || outside.after != 0 {
		t.Fatalf("run before start was marked: %+v", outside)
	}
	late := &soloTrace{name: "TestA", sawRun: true, sawEnd: true, runAt: start.Add(10), endAt: start.Add(elapsed + time.Nanosecond)}
	late.splitProcess(start, elapsed)
	if late.marked || late.process != elapsed {
		t.Fatalf("end after process was marked: %+v", late)
	}
}

func TestSoloProfileMarkedStatus(t *testing.T) {
	for _, kind := range []string{"--- PASS: ", "--- FAIL: ", "--- SKIP: "} {
		tr := &soloTrace{name: "TestA"}
		tr.onLine(soloMark("=== RUN   ", "TestA"))
		tr.onLine(soloMark(kind, "TestA (0.00s)"))
		if !tr.sawRun || !tr.sawEnd || tr.runAt.IsZero() || tr.endAt.IsZero() {
			t.Fatalf("%s was not a terminal after RUN", kind)
		}
		elapsed := tr.endAt.Sub(tr.runAt.Add(-3)) + 4
		tr.splitProcess(tr.runAt.Add(-3), elapsed)
		if !tr.marked || tr.before != 3 || tr.after != 4 || tr.before+tr.body+tr.after != tr.process {
			t.Fatalf("%s split marked=%v before=%s after=%s process=%s", kind, tr.marked, tr.before, tr.after, tr.process)
		}
	}
}

func TestSoloProfileBasicHasNoCallback(t *testing.T) {
	tr := &soloTrace{name: "TestA"}
	if soloEventsOnLine(soloProfileBasic, tr) != nil {
		t.Fatal("basic mode installed an output callback")
	}
	if soloEventsOnLine(soloProfileOff, tr) != nil {
		t.Fatal("off mode installed an output callback")
	}
	if soloEventsOnLine(soloProfileEvents, nil) != nil {
		t.Fatal("events mode without a trace installed a callback")
	}
	if soloEventsOnLine(soloProfileEvents, tr) == nil {
		t.Fatal("events mode did not install the callback")
	}
	tr.splitProcess(time.Unix(0, 0), 10)
	if tr.marked || tr.before != 0 || tr.body != 0 || tr.after != 0 || tr.process != 10 {
		t.Fatalf("basic-shaped row without events: %+v", tr)
	}
}

func TestSoloProfileModeFromEnv(t *testing.T) {
	t.Setenv("GK_SOLO_PROFILE", "")
	if soloProfileModeFromEnv() != soloProfileOff {
		t.Fatal("empty")
	}
	t.Setenv("GK_SOLO_PROFILE", "verbose")
	if soloProfileModeFromEnv() != soloProfileOff {
		t.Fatal("other value enabled profiling")
	}
	t.Setenv("GK_SOLO_PROFILE", "basic")
	if soloProfileModeFromEnv() != soloProfileBasic {
		t.Fatal("basic")
	}
	t.Setenv("GK_SOLO_PROFILE", "events")
	if soloProfileModeFromEnv() != soloProfileEvents {
		t.Fatal("events")
	}
}

func TestSoloProfileJSONKeepsZeroFields(t *testing.T) {
	var buf bytes.Buffer
	writeSoloProfiles(&buf, []soloTrace{
		{pkg: ".", name: "TestZ", outcome: exitedNonZero, work: 3, marked: false},
		{pkg: "", name: "TestRoot", process: 9, marked: true, before: 1, body: 5, after: 3},
	})
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	wantKeys := []string{"pkg", "name", "outcome", "work_ns", "acquire_ns", "release_ns", "spawn_ns", "process_ns", "cleanup_ns", "before_ns", "body_ns", "after_ns", "marked"}
	for i, line := range lines {
		payload, ok := strings.CutPrefix(line, "SOLO=")
		if !ok || strings.Contains(payload, " ") {
			t.Fatalf("line %d = %q", i, line)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(payload), &got); err != nil {
			t.Fatal(err)
		}
		if _, ok := got["fresh"]; ok {
			t.Fatalf("unexpected fresh in %s", payload)
		}
		for _, k := range wantKeys {
			if _, ok := got[k]; !ok {
				t.Fatalf("line %d missing %s in %s", i, k, payload)
			}
		}
	}
	if !strings.Contains(lines[0], `"pkg":"."`) || !strings.Contains(lines[0], `"outcome":1`) || !strings.Contains(lines[0], `"acquire_ns":0`) || !strings.Contains(lines[0], `"marked":false`) {
		t.Fatalf("zero row: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"pkg":""`) || !strings.Contains(lines[1], `"process_ns":9`) || !strings.Contains(lines[1], `"marked":true`) {
		t.Fatalf("marked row: %s", lines[1])
	}
}
