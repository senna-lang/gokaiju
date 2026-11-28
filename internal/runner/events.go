//go:build darwin || linux

package runner

// Responsibilities of this file: following which top-level test of a running
// test binary is running, from the binary's own output, so that a test that
// has run far past the time it takes alone can be stopped without waiting for
// the limit of the whole run.
//
// The binary is run with -test.v=test2json (the mode `go test -json` uses).
// Besides the test's own output it then prints event lines that start with a
// marker byte (0x16): "=== RUN   TestA", "=== PAUSE TestA", "=== CONT  TestA",
// "--- PASS: TestA (0.01s)" (also FAIL and SKIP). Only a line with the marker is
// an event; a line a test prints itself that looks like one has none and is
// not mistaken for it. Nothing of the output is kept: it is read line by line
// as it arrives, lines longer than maxEventLine are dropped (an event is short)
// and the rest is thrown away.
//
// The watcher keeps one clock per running top-level test, whose limit comes
// from the caller (a test without one, because it fails alone and was never
// measured, has no clock). Subtests belong to their top-level test. A test
// that calls t.Parallel pauses; the paused tests resume only after the
// sequential ones are done, and from then on several run at once, so that how
// long one takes says little about how long it takes alone. At the first
// resume the watcher gives up all per-test clocks; the limit of the whole run
// is not its business and stays.

import (
	"bytes"
	"strings"
	"sync"
	"time"
)

// testMarker is the byte the testing package puts in front of an event line
// in -test.v=test2json mode.
const testMarker = '\x16'

// maxEventLine is the longest line looked at; longer ones are dropped.
const maxEventLine = 4096

type eventKind int

const (
	eventRun   eventKind = iota + 1 // a test started
	eventPause                      // a test called t.Parallel and waits
	eventCont                       // a paused test resumed
	eventEnd                        // a test finished (passed or failed)
	eventSkip                       // a test finished by being skipped
)

// event is one event line: what happened to which test.
type event struct {
	kind eventKind
	test string
}

// parseEvent reads one line of output. It reports false for everything that is
// not an event line: a line without the marker, and events the watcher has no
// use for ("=== NAME" only says whose output follows).
func parseEvent(line []byte) (event, bool) {
	i := bytes.IndexByte(line, testMarker)
	if i < 0 {
		return event{}, false
	}
	s := strings.TrimRight(string(line[i+1:]), "\r")
	for _, p := range []struct {
		prefix string
		kind   eventKind
	}{
		{"=== RUN   ", eventRun},
		{"=== PAUSE ", eventPause},
		{"=== CONT  ", eventCont},
		{"--- PASS: ", eventEnd},
		{"--- FAIL: ", eventEnd},
		{"--- SKIP: ", eventSkip},
	} {
		rest, ok := strings.CutPrefix(s, p.prefix)
		if !ok {
			continue
		}
		if p.kind == eventEnd || p.kind == eventSkip {
			// "name (0.01s)": the name has no spaces.
			rest, _, _ = strings.Cut(rest, " ")
		}
		if rest == "" {
			return event{}, false
		}
		return event{kind: p.kind, test: rest}, true
	}
	return event{}, false
}

// lineWriter splits what is written to it into lines and passes each to emit.
// It keeps at most maxEventLine bytes of the line being read and nothing of
// the lines before.
type lineWriter struct {
	buf      []byte
	dropping bool // the current line is over the limit: skip to its end
	emit     func(line []byte)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.add(p)
			break
		}
		w.add(p[:i])
		if !w.dropping {
			w.emit(w.buf)
		}
		w.buf, w.dropping = w.buf[:0], false
		p = p[i+1:]
	}
	return n, nil
}

func (w *lineWriter) add(chunk []byte) {
	if w.dropping {
		return
	}
	if len(w.buf)+len(chunk) > maxEventLine {
		w.buf, w.dropping = w.buf[:0], true
		return
	}
	w.buf = append(w.buf, chunk...)
}

// watcher keeps the clocks of the running top-level tests (see the top of the
// file).
type watcher struct {
	limit    func(test string) (time.Duration, bool)
	stopTest func(test string)

	mu       sync.Mutex
	clocks   map[string]*time.Timer
	parallel bool // some test has resumed: no per-test clocks any more
	closed   bool
}

// newWatcher returns a watcher that calls stopTest(name), from another
// goroutine, when the test name has been running for longer than limit(name).
func newWatcher(limit func(string) (time.Duration, bool), stopTest func(string)) *watcher {
	return &watcher{limit: limit, stopTest: stopTest, clocks: make(map[string]*time.Timer)}
}

// handleLine reads one line of the binary's output.
func (w *watcher) handleLine(line []byte) {
	ev, ok := parseEvent(line)
	if !ok || strings.Contains(ev.test, "/") {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	switch ev.kind {
	case eventRun:
		w.start(ev.test)
	case eventPause, eventEnd, eventSkip:
		w.stopClock(ev.test)
	case eventCont:
		w.parallel = true
		for name := range w.clocks {
			w.stopClock(name)
		}
	}
}

// start sets the clock of test; w.mu is held.
func (w *watcher) start(test string) {
	if w.parallel {
		return
	}
	limit, ok := w.limit(test)
	if !ok {
		return
	}
	w.stopClock(test)
	var t *time.Timer
	t = time.AfterFunc(limit, func() {
		w.mu.Lock()
		current := !w.closed && w.clocks[test] == t
		if current {
			delete(w.clocks, test)
		}
		w.mu.Unlock()
		if current {
			w.stopTest(test)
		}
	})
	w.clocks[test] = t
}

// stopClock stops and forgets the clock of test; w.mu is held.
func (w *watcher) stopClock(test string) {
	if t, ok := w.clocks[test]; ok {
		t.Stop()
		delete(w.clocks, test)
	}
}

// stop ends the watching: no clock fires after it returns.
func (w *watcher) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	for name := range w.clocks {
		w.stopClock(name)
	}
}
