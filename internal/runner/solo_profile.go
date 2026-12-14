//go:build darwin || linux

package runner

// Solo profiling is an isolated measurement of each test Measure runs alone.
// It is off unless GK_SOLO_PROFILE is "events" or "basic". Nothing else in the
// runner reads the variable: listing, the suite run, and mutant rechecks are
// not instrumented.
//
// A non-nil *soloTrace is the only switch. Callers pass one per solo test and
// leave it nil otherwise, so the off path takes no extra clocks and allocates
// nothing for the profile.
//
// process is the existing run elapsed: from before cmd.Start through cmd.Wait.
// Spawn is inside that window, measured on the starter goroutine. Markers are
// observed on the output goroutine, so spawn can overlap them and is not a
// slice of before. When the test's own RUN and PASS/FAIL/SKIP were both
// observed inside the window, before+body+after equals process exactly and
// spawn is not added again. Subtest lines are not markers. An incomplete pair
// leaves the test unmarked and the three splits zero.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

type soloProfileMode int

const (
	soloProfileOff soloProfileMode = iota
	soloProfileBasic
	soloProfileEvents
)

func soloProfileModeFromEnv() soloProfileMode {
	switch os.Getenv("GK_SOLO_PROFILE") {
	case "basic":
		return soloProfileBasic
	case "events":
		return soloProfileEvents
	default:
		return soloProfileOff
	}
}

// soloTrace is one solo test's profile. Event fields are written from the
// output callback and read only after cmd.Wait returns.
type soloTrace struct {
	pkg  string
	name string

	outcome outcome
	work    time.Duration
	acquire time.Duration
	release time.Duration
	spawn   time.Duration
	process time.Duration
	cleanup time.Duration
	before  time.Duration
	body    time.Duration
	after   time.Duration
	marked  bool

	sawRun bool
	sawEnd bool
	runAt  time.Time
	endAt  time.Time
}

// onLine is request.onLine in events mode only. It keeps the first RUN of this
// test and the last PASS, FAIL, or SKIP of the same name. Nested tests and
// every other line are ignored, and the clock is read only for a kept marker.
func (t *soloTrace) onLine(line []byte) {
	ev, ok := parseEvent(line)
	if !ok || ev.test != t.name {
		return
	}
	switch ev.kind {
	case eventRun:
		if t.sawRun {
			return
		}
		t.sawRun = true
		t.runAt = time.Now()
	case eventEnd, eventSkip:
		if !t.sawRun {
			return
		}
		t.sawEnd = true
		t.endAt = time.Now()
	}
}

// splitProcess records process as the existing elapsed and, when a RUN/end
// pair falls inside that window, the exact before/body/after split. spawn is
// not added: it already sits inside process, and can overlap the markers.
func (t *soloTrace) splitProcess(start time.Time, elapsed time.Duration) {
	t.process = elapsed
	t.marked = false
	t.before, t.body, t.after = 0, 0, 0
	if !t.sawRun || !t.sawEnd {
		return
	}
	end := start.Add(elapsed)
	if t.runAt.Before(start) || t.endAt.Before(t.runAt) || t.endAt.After(end) {
		return
	}
	t.before = t.runAt.Sub(start)
	t.body = t.endAt.Sub(t.runAt)
	t.after = end.Sub(t.endAt)
	t.marked = true
}

func soloEventsOnLine(mode soloProfileMode, tr *soloTrace) func([]byte) {
	if mode != soloProfileEvents || tr == nil {
		return nil
	}
	return tr.onLine
}

type soloProfileJSON struct {
	Pkg       string `json:"pkg"`
	Name      string `json:"name"`
	Outcome   int    `json:"outcome"`
	WorkNS    int64  `json:"work_ns"`
	AcquireNS int64  `json:"acquire_ns"`
	ReleaseNS int64  `json:"release_ns"`
	SpawnNS   int64  `json:"spawn_ns"`
	ProcessNS int64  `json:"process_ns"`
	CleanupNS int64  `json:"cleanup_ns"`
	BeforeNS  int64  `json:"before_ns"`
	BodyNS    int64  `json:"body_ns"`
	AfterNS   int64  `json:"after_ns"`
	Marked    bool   `json:"marked"`
}

func (t soloTrace) jsonRow() soloProfileJSON {
	return soloProfileJSON{
		Pkg:       t.pkg,
		Name:      t.name,
		Outcome:   int(t.outcome),
		WorkNS:    int64(t.work),
		AcquireNS: int64(t.acquire),
		ReleaseNS: int64(t.release),
		SpawnNS:   int64(t.spawn),
		ProcessNS: int64(t.process),
		CleanupNS: int64(t.cleanup),
		BeforeNS:  int64(t.before),
		BodyNS:    int64(t.body),
		AfterNS:   int64(t.after),
		Marked:    t.marked,
	}
}

// writeSoloProfiles writes one SOLO= line per trace. Measure calls it once,
// after the solo block has finished, so workers never print while they time.
func writeSoloProfiles(w io.Writer, traces []soloTrace) {
	for i := range traces {
		b, err := json.Marshal(traces[i].jsonRow())
		if err != nil {
			continue
		}
		fmt.Fprintf(w, "SOLO=%s\n", b)
	}
}

func emitSoloProfiles(traces []soloTrace) {
	if len(traces) == 0 {
		return
	}
	writeSoloProfiles(os.Stderr, traces)
}
