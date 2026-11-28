//go:build darwin || linux

package runner

// Responsibilities of this file: knowing, from the run of the whole suite,
// which tests reached which mutation site or probe in the order the suite
// runs, and using that to choose the tests that confirm a survivor.
//
// A binary that marks its tests (Binary.MarksTests) writes a test line
// ("t<name>") to the cover file when a top-level test starts and records every
// site once per section between test lines (see mutant.EnvCover). Reading the
// cover file of the run of the whole suite as sections gives the reach of each
// test as it ran there, after the state the tests before it left, which a test
// alone cannot show: a test that reaches a site only in that state, or that
// reaches it after another test did, is in the sections and not in the solo
// runs or in the first-reach record.
//
// The sections are trusted only if everything adds up (testReach): the binary
// marks its tests, every test that ran has a section (the event lines of the
// run say which ran and which were skipped), the sections come in the order of
// the listing and none is repeated. Otherwise there is no per-test record and
// the callers keep to the whole suite.
//
// A survivor is confirmed by the tests that can matter to it (confirmSet): the
// tests that reach its site alone, in the run of the whole suite or, because
// they fail alone, in neither (they are not in the table and nothing is known
// about them), in the order of the listing. The tests left out do not reach the
// site, so the mutant cannot change what they do; what they leave behind for
// the tests after them is missing, which can matter only to a test that
// behaves differently without it, and the set is checked without a mutant
// before a failure of it counts (Profile.holds).

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// Site is where a mutant is, in the terms of the reach records: the number of
// a mutation site, or of a probe at the start of a function that holds a
// Fallback mutant. The zero Site means that it is not known.
type Site struct {
	Probe bool
	ID    int
}

// MutantSite is the site of an Embedded mutant.
func MutantSite(id int) Site { return Site{ID: id} }

// ProbeSite is the site of a Fallback mutant that has a probe.
func ProbeSite(id int) Site { return Site{Probe: true, ID: id} }

// has reports whether the site is in the reach.
func (r reach) has(s Site) bool {
	set := r.mutants
	if s.Probe {
		set = r.probes
	}
	_, ok := set[s.ID]
	return ok
}

// section is the reach recorded after a test line.
type section struct {
	test  string
	reach reach
}

// coverLog is a cover file read as sections: init is what was reached before
// the first test line (package initialisation, TestMain).
type coverLog struct {
	init     reach
	sections []section
}

func newReach() reach { return reach{mutants: map[int]struct{}{}, probes: map[int]struct{}{}} }

// parseCover reads a cover file. Only complete lines count: whatever follows
// the last newline was cut short by a killed process. Lines that are none of a
// reach or a test line are ignored.
func parseCover(data []byte) coverLog {
	log := coverLog{init: newReach()}
	end := strings.LastIndexByte(string(data), '\n')
	if end < 0 {
		return log
	}
	cur := &log.init
	for line := range strings.SplitSeq(string(data[:end]), "\n") {
		if name, ok := strings.CutPrefix(line, mutant.CoverTestPrefix); ok {
			if name == "" {
				continue
			}
			log.sections = append(log.sections, section{test: name, reach: newReach()})
			cur = &log.sections[len(log.sections)-1].reach
			continue
		}
		var set map[int]struct{}
		var digits string
		switch {
		case strings.HasPrefix(line, mutant.CoverMutantPrefix):
			set, digits = cur.mutants, line[len(mutant.CoverMutantPrefix):]
		case strings.HasPrefix(line, mutant.CoverProbePrefix):
			set, digits = cur.probes, line[len(mutant.CoverProbePrefix):]
		default:
			continue
		}
		if id, err := strconv.Atoi(digits); err == nil && id > 0 {
			set[id] = struct{}{}
		}
	}
	return log
}

// union is everything the log reached, in any section.
func (l coverLog) union() reach {
	u := newReach()
	add := func(r reach) {
		for id := range r.mutants {
			u.mutants[id] = struct{}{}
		}
		for id := range r.probes {
			u.probes[id] = struct{}{}
		}
	}
	add(l.init)
	for _, s := range l.sections {
		add(s.reach)
	}
	return u
}

// ranTests records which top-level tests the run of the whole suite started,
// which of those it skipped and how long each took there, from the event lines
// of the run (events.go). The times are taken as the lines arrive.
type ranTests struct {
	order   []string
	started map[string]bool
	skipped map[string]bool
	began   map[string]time.Time
	took    map[string]time.Duration
	// parallel: a top-level test paused or resumed (t.Parallel), so tests
	// overlapped and the sections of the cover file are not one test each.
	parallel bool
}

func newRanTests() *ranTests {
	return &ranTests{
		started: map[string]bool{}, skipped: map[string]bool{},
		began: map[string]time.Time{}, took: map[string]time.Duration{},
	}
}

// handleLine reads one line of the output of the run.
func (r *ranTests) handleLine(line []byte) {
	ev, ok := parseEvent(line)
	if !ok || strings.Contains(ev.test, "/") {
		return
	}
	switch ev.kind {
	case eventRun:
		if !r.started[ev.test] {
			r.started[ev.test] = true
			r.order = append(r.order, ev.test)
			r.began[ev.test] = time.Now()
		}
	case eventEnd, eventSkip:
		if t, ok := r.began[ev.test]; ok {
			r.took[ev.test] = time.Since(t)
		}
		if ev.kind == eventSkip {
			r.skipped[ev.test] = true
		}
	case eventPause, eventCont:
		r.parallel = true
	}
}

// testReach is the reach of each test in the run of the whole suite.
type testReach struct {
	init   reach
	byTest map[string]reach
}

// buildTestReach turns the cover log of the run of the whole suite into the
// reach of each test, or returns nil when the log cannot be trusted as that:
// the binary does not mark its tests; top-level tests ran in parallel (which
// the marking cannot see when t.Parallel is called from a helper elsewhere); a
// test that ran and was not skipped has no section; a section is for a test
// that is not in the listing, or comes after a section of a test that is later
// in the listing, or repeats one.
func buildTestReach(marks bool, names []string, ran *ranTests, log coverLog) *testReach {
	if !marks || ran.parallel {
		return nil
	}
	index := make(map[string]int, len(names))
	for i, n := range names {
		index[n] = i
	}
	tr := &testReach{init: log.init, byTest: make(map[string]reach, len(log.sections))}
	last := -1
	for _, s := range log.sections {
		i, ok := index[s.test]
		if !ok || i <= last {
			return nil
		}
		last = i
		tr.byTest[s.test] = s.reach
	}
	for _, name := range ran.order {
		if _, ok := tr.byTest[name]; !ok && !ran.skipped[name] {
			return nil
		}
	}
	return tr
}

// confirmSet returns the tests that confirm a survivor at site, in the order
// of the listing: those that reach it alone, those that reached it in the run
// of the whole suite and those that are not in the table. It returns nil, the
// whole suite, when no sound smaller set is known: the site is not known, there
// is no per-test record of the run of the whole suite, the site was reached
// before the first test (initialisation, TestMain: whatever the tests, the
// mutant is there), or the set would be every test anyway.
func (p *Profile) confirmSet(site Site) []string {
	if site.ID == 0 || p.tr == nil || p.tr.init.has(site) {
		return nil
	}
	solo := p.mutantTests[site.ID]
	if site.Probe {
		solo = p.probeTests[site.ID]
	}
	var set []string
	for _, name := range p.names {
		_, inTable := p.times[name]
		if !inTable || slices.Contains(solo, name) || p.tr.byTest[name].has(site) {
			set = append(set, name)
		}
	}
	if len(set) == len(p.names) {
		return nil
	}
	return set
}
