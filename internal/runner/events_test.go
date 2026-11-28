//go:build darwin || linux

package runner

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseEvent(t *testing.T) {
	const m = "\x16"
	tests := []struct {
		name string
		line string
		want event
		ok   bool
	}{
		{"run", m + "=== RUN   TestA", event{eventRun, "TestA"}, true},
		{"run of a subtest", m + "=== RUN   TestA/sub", event{eventRun, "TestA/sub"}, true},
		{"pause", m + "=== PAUSE TestP1", event{eventPause, "TestP1"}, true},
		{"cont", m + "=== CONT  TestP1", event{eventCont, "TestP1"}, true},
		{"pass", m + "--- PASS: TestA (0.01s)", event{eventEnd, "TestA"}, true},
		{"fail", m + "--- FAIL: TestC (0.00s)", event{eventEnd, "TestC"}, true},
		{"skip", m + "--- SKIP: TestB (0.00s)", event{eventSkip, "TestB"}, true},
		{"end of a subtest", m + "--- PASS: TestA/sub (0.01s)", event{eventEnd, "TestA/sub"}, true},
		{"example", m + "=== RUN   Example", event{eventRun, "Example"}, true},
		{"marker in the middle of a line", "partial output" + m + "=== RUN   TestA", event{eventRun, "TestA"}, true},
		{"carriage return", m + "=== RUN   TestA\r", event{eventRun, "TestA"}, true},

		// What the output attribution and the tests' own output look like.
		{"name switch is not a start", m + "=== NAME  TestA", event{}, false},
		{"name switch without a name", m + "=== NAME  ", event{}, false},
		{"a test's own RUN line has no marker", "=== RUN   TestFake", event{}, false},
		{"a test's own PASS line has no marker", "--- PASS: TestFake (0.00s)", event{}, false},
		{"log output", "    a_test.go:12: hello", event{}, false},
		{"final result", "FAIL", event{}, false},
		{"marker alone", m, event{}, false},
		{"unknown event", m + "=== FROB  TestA", event{}, false},
		{"run without a name", m + "=== RUN   ", event{}, false},
		{"empty", "", event{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseEvent([]byte(tt.line))
			if ok != tt.ok || got != tt.want {
				t.Errorf("parseEvent(%q) = %+v, %v; want %+v, %v", tt.line, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestLineWriterSplitsLinesAcrossWrites(t *testing.T) {
	var got []string
	w := &lineWriter{emit: func(line []byte) { got = append(got, string(line)) }}
	for _, chunk := range []string{"first\nsec", "ond\n\nth", "ird", "\nfourth"} {
		if n, err := w.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatalf("Write(%q) = %d, %v", chunk, n, err)
		}
	}
	want := []string{"first", "second", "", "third"} // "fourth" has no newline yet
	if !reflect.DeepEqual(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

// Nothing is kept: a line longer than the limit is dropped as a whole (it
// cannot be an event line), the one after it is read normally, and the buffer
// does not grow.
func TestLineWriterBoundsMemoryAndDropsLongLines(t *testing.T) {
	var got []string
	w := &lineWriter{emit: func(line []byte) { got = append(got, string(line)) }}
	long := strings.Repeat("x", 10*maxEventLine)
	for i := 0; i < len(long); i += 1000 {
		w.Write([]byte(long[i:min(i+1000, len(long))]))
	}
	w.Write([]byte("\nshort\n"))
	if !reflect.DeepEqual(got, []string{"short"}) {
		t.Errorf("lines = %q, want only the short one", got)
	}
	if cap(w.buf) > 2*maxEventLine {
		t.Errorf("buffer capacity %d grew past the line limit %d", cap(w.buf), maxEventLine)
	}
}

// fire collects the names of the tests the watcher stopped.
type fire struct {
	mu    sync.Mutex
	names []string
}

func (f *fire) add(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.names = append(f.names, name)
}

func (f *fire) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.names...)
}

func limits(m map[string]time.Duration) func(string) (time.Duration, bool) {
	return func(name string) (time.Duration, bool) { d, ok := m[name]; return d, ok }
}

func feed(w *watcher, lines ...string) {
	for _, l := range lines {
		w.handleLine([]byte(l))
	}
}

const mk = "\x16"

func TestWatcherStopsATestThatRunsPastItsLimit(t *testing.T) {
	var f fire
	w := newWatcher(limits(map[string]time.Duration{"TestA": 50 * time.Millisecond}), f.add)
	defer w.stop()
	feed(w, mk+"=== RUN   TestA")
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); !reflect.DeepEqual(got, []string{"TestA"}) {
		t.Errorf("stopped %v, want [TestA]", got)
	}
}

func TestWatcherLeavesATestThatEndsInTime(t *testing.T) {
	var f fire
	w := newWatcher(limits(map[string]time.Duration{"TestA": 100 * time.Millisecond}), f.add)
	defer w.stop()
	feed(w, mk+"=== RUN   TestA", mk+"--- PASS: TestA (0.00s)")
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); len(got) != 0 {
		t.Errorf("stopped %v, want nothing: the test ended", got)
	}
}

// A test that is not in the table (it fails alone) has no limit of its own,
// and a subtest is part of its top-level test.
func TestWatcherIgnoresTestsWithoutALimitAndSubtests(t *testing.T) {
	var f fire
	w := newWatcher(limits(map[string]time.Duration{"TestA": 50 * time.Millisecond}), f.add)
	defer w.stop()
	feed(w, mk+"=== RUN   TestUnknown", mk+"=== RUN   TestA", mk+"=== RUN   TestA/sub", mk+"--- PASS: TestA/sub (0.00s)")
	time.Sleep(300 * time.Millisecond)
	// TestA is still running (the subtest ending does not end it): stopped once.
	if got := f.got(); !reflect.DeepEqual(got, []string{"TestA"}) {
		t.Errorf("stopped %v, want only TestA, after its own limit", got)
	}
}

// Lines of a test's own output are not events.
func TestWatcherIgnoresLinesWithoutTheMarker(t *testing.T) {
	var f fire
	w := newWatcher(limits(map[string]time.Duration{"TestA": 50 * time.Millisecond}), f.add)
	defer w.stop()
	feed(w, "=== RUN   TestA")
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); len(got) != 0 {
		t.Errorf("stopped %v on a line a test wrote itself", got)
	}
	// And a fake end does not stop the clock of the real test.
	feed(w, mk+"=== RUN   TestA", "--- PASS: TestA (0.00s)")
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); !reflect.DeepEqual(got, []string{"TestA"}) {
		t.Errorf("stopped %v, want [TestA]: a fake PASS line must not end the test", got)
	}
}

// A paused test is not running; it runs again at CONT. Once any test resumes
// the package is in its parallel phase, several tests run at once and the time
// of one says little about the time it would take alone: no more per-test
// limits (the limit of the whole run remains).
func TestWatcherGivesUpPerTestLimitsOnceTestsRunInParallel(t *testing.T) {
	var f fire
	short := 50 * time.Millisecond
	w := newWatcher(limits(map[string]time.Duration{"TestP1": short, "TestP2": short}), f.add)
	defer w.stop()
	feed(w, mk+"=== RUN   TestP1", mk+"=== PAUSE TestP1", mk+"=== RUN   TestP2", mk+"=== PAUSE TestP2")
	time.Sleep(200 * time.Millisecond) // paused: no clock runs
	if got := f.got(); len(got) != 0 {
		t.Fatalf("stopped %v while paused", got)
	}
	feed(w, mk+"=== CONT  TestP1", mk+"=== CONT  TestP2")
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); len(got) != 0 {
		t.Errorf("stopped %v in the parallel phase, want nothing", got)
	}
}

// A sequential test after a test that paused (called t.Parallel) is still
// watched: the parallel tests only resume after the sequential ones.
func TestWatcherStillWatchesSequentialTestsAfterAPause(t *testing.T) {
	var f fire
	w := newWatcher(limits(map[string]time.Duration{"TestA": 50 * time.Millisecond, "TestB": 50 * time.Millisecond}), f.add)
	defer w.stop()
	feed(w, mk+"=== RUN   TestA", mk+"=== PAUSE TestA", mk+"=== RUN   TestB")
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); !reflect.DeepEqual(got, []string{"TestB"}) {
		t.Errorf("stopped %v, want [TestB]", got)
	}
}

func TestWatcherStopCancelsPendingClocks(t *testing.T) {
	var f fire
	w := newWatcher(limits(map[string]time.Duration{"TestA": 50 * time.Millisecond}), f.add)
	feed(w, mk+"=== RUN   TestA")
	w.stop()
	time.Sleep(300 * time.Millisecond)
	if got := f.got(); len(got) != 0 {
		t.Errorf("stopped %v after stop", got)
	}
}

// The limit counts the whole line, however it arrives: a line of exactly
// maxEventLine bytes is kept, one byte more and it is dropped.
func TestLineWriterLimitIsOnTheWholeLine(t *testing.T) {
	for _, tc := range []struct {
		length int
		kept   bool
	}{
		{maxEventLine, true},
		{maxEventLine + 1, false},
	} {
		var got []string
		w := &lineWriter{emit: func(line []byte) { got = append(got, string(line)) }}
		line := strings.Repeat("x", tc.length)
		half := tc.length / 2
		w.Write([]byte(line[:half]))
		w.Write([]byte(line[half:]))
		w.Write([]byte("\n"))
		if kept := len(got) == 1 && got[0] == line; kept != tc.kept {
			t.Errorf("line of %d bytes in two writes: kept = %v, want %v", tc.length, kept, tc.kept)
		}
	}
}

// A chunk that takes the line over the limit is not buffered, however large it
// is compared with what is already there.
func TestLineWriterDoesNotBufferAnOversizedChunk(t *testing.T) {
	w := &lineWriter{emit: func([]byte) {}}
	w.Write([]byte(strings.Repeat("x", 100)))
	w.Write([]byte(strings.Repeat("y", 50*maxEventLine)))
	if len(w.buf) > maxEventLine || cap(w.buf) > 2*maxEventLine {
		t.Errorf("buffer holds %d bytes (capacity %d) of a line over the limit %d", len(w.buf), cap(w.buf), maxEventLine)
	}
}
