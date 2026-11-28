//go:build darwin || linux

package runner

import (
	"reflect"
	"sort"
	"testing"
	"time"
)

func ids(m map[int]struct{}) []int {
	out := []int{}
	for id := range m {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

func TestParseCoverSplitsSectionsAtTestLines(t *testing.T) {
	data := "m1\np2\n" + // before any test: initialisation
		"tTestA\nm3\nm1\n" +
		"tTestB\np2\n" +
		"tTestC\n" +
		"m9" // cut short: no newline
	log := parseCover([]byte(data))
	if got := ids(log.init.mutants); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("init mutants = %v, want [1]", got)
	}
	if got := ids(log.init.probes); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("init probes = %v, want [2]", got)
	}
	type sec struct {
		test    string
		mutants []int
		probes  []int
	}
	var got []sec
	for _, s := range log.sections {
		got = append(got, sec{s.test, ids(s.reach.mutants), ids(s.reach.probes)})
	}
	want := []sec{
		{"TestA", []int{1, 3}, []int{}},
		{"TestB", []int{}, []int{2}},
		{"TestC", []int{}, []int{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sections = %+v\nwant       %+v", got, want)
	}
	u := log.union()
	if got := ids(u.mutants); !reflect.DeepEqual(got, []int{1, 3}) {
		t.Errorf("union mutants = %v, want [1 3] (m9 was cut short)", got)
	}
}

func TestParseCoverIgnoresOtherLines(t *testing.T) {
	log := parseCover([]byte("t\nzz\nm0\nm-1\nmx\nm4\n"))
	if len(log.sections) != 0 {
		t.Errorf("sections = %v, want none: a test line needs a name", log.sections)
	}
	if got := ids(log.init.mutants); !reflect.DeepEqual(got, []int{4}) {
		t.Errorf("mutants = %v, want [4]", got)
	}
}

func ranOf(started []string, skipped ...string) *ranTests {
	r := newRanTests()
	for _, n := range started {
		r.handleLine([]byte("\x16=== RUN   " + n))
	}
	for _, n := range skipped {
		r.handleLine([]byte("\x16--- SKIP: " + n + " (0.00s)"))
	}
	return r
}

func logOf(tests ...string) coverLog {
	l := coverLog{init: newReach()}
	for _, n := range tests {
		l.sections = append(l.sections, section{test: n, reach: newReach()})
	}
	return l
}

func TestBuildTestReach(t *testing.T) {
	names := []string{"TestA", "TestB", "TestC", "TestD"}
	tests := []struct {
		name  string
		marks bool
		ran   *ranTests
		log   coverLog
		ok    bool
	}{
		{"every test has a section", true, ranOf(names), logOf(names...), true},
		{"the binary does not mark its tests", false, ranOf(names), logOf(names...), false},
		{"a test that ran has no section", true, ranOf(names), logOf("TestA", "TestB", "TestD"), false},
		{"a test that was skipped may have none", true, ranOf(names, "TestC"), logOf("TestA", "TestB", "TestD"), true},
		{"a test that did not run needs none", true, ranOf([]string{"TestA", "TestB"}), logOf("TestA", "TestB"), true},
		{"sections in another order than the listing", true, ranOf(names), logOf("TestA", "TestC", "TestB", "TestD"), false},
		{"a section repeated", true, ranOf(names), logOf("TestA", "TestA", "TestB", "TestC", "TestD"), false},
		{"a section of a test that is not listed", true, ranOf(names), logOf("TestA", "TestX", "TestB", "TestC", "TestD"), false},
		{"no test ran and no section", true, ranOf(nil), logOf(), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildTestReach(tt.marks, names, tt.ran, tt.log)
			if (got != nil) != tt.ok {
				t.Errorf("buildTestReach = %v, want usable = %v", got, tt.ok)
			}
		})
	}
}

func TestRanTestsReadsOnlyMarkedTopLevelEvents(t *testing.T) {
	r := newRanTests()
	for _, l := range []string{
		"\x16=== RUN   TestA", "\x16=== RUN   TestA/sub", "=== RUN   TestFake", // no marker: not an event
		"\x16=== RUN   TestB", "\x16--- SKIP: TestB (0.00s)", "\x16--- SKIP: TestA/sub (0.00s)",
	} {
		r.handleLine([]byte(l))
	}
	if !reflect.DeepEqual(r.order, []string{"TestA", "TestB"}) {
		t.Errorf("order = %v, want [TestA TestB]", r.order)
	}
	if !r.skipped["TestB"] || r.skipped["TestA"] {
		t.Errorf("skipped = %v, want only TestB", r.skipped)
	}
}

// profileWith makes a profile as Measure would: names in listing order, the
// tests that pass alone with their solo reach, and the reach of each test in
// the whole run.
func profileWith(names, table []string, solo map[int][]string, soloProbes map[int][]string, init reach, whole map[string]reach) *Profile {
	p := &Profile{
		names:       names,
		listed:      len(names),
		tests:       table,
		times:       map[string]time.Duration{},
		mutantTests: solo,
		probeTests:  soloProbes,
		tr:          &testReach{init: init, byTest: whole},
	}
	for _, n := range table {
		p.times[n] = time.Millisecond
	}
	return p
}

func reachOf(mutants []int, probes []int) reach {
	r := newReach()
	for _, id := range mutants {
		r.mutants[id] = struct{}{}
	}
	for _, id := range probes {
		r.probes[id] = struct{}{}
	}
	return r
}

func TestConfirmSet(t *testing.T) {
	names := []string{"T1", "T2", "T3", "T4", "T5"}
	whole := map[string]reach{
		"T1": reachOf(nil, nil),
		"T2": reachOf([]int{1}, []int{7}),
		"T3": reachOf([]int{2}, nil),
		"T4": reachOf([]int{1}, nil), // reaches 1 only in the whole run, after T2
		"T5": reachOf(nil, nil),
	}
	table := []string{"T1", "T2", "T3", "T5"} // T4 fails alone
	solo := map[int][]string{1: {"T2"}, 2: {"T3"}}
	probes := map[int][]string{7: {"T2"}}
	p := profileWith(names, table, solo, probes, reachOf([]int{9}, nil), whole)

	tests := []struct {
		name string
		p    *Profile
		site Site
		want []string
	}{
		{"alone, in the whole run and not in the table", p, MutantSite(1), []string{"T2", "T4"}},
		{"only the one that reaches it", p, MutantSite(2), []string{"T3", "T4"}},
		{"a probe", p, ProbeSite(7), []string{"T2", "T4"}},
		{"a site nobody reaches still has the tests that are not in the table", p, MutantSite(5), []string{"T4"}},
		{"reached before any test", p, MutantSite(9), nil},
		{"unknown site", p, Site{}, nil},
		{"no per-test reach", &Profile{names: names, times: map[string]time.Duration{}}, MutantSite(1), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.confirmSet(tt.site); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("confirmSet(%+v) = %v, want %v", tt.site, got, tt.want)
			}
		})
	}

	t.Run("every test is the whole suite", func(t *testing.T) {
		all := map[string]reach{"T1": reachOf([]int{1}, nil), "T2": reachOf([]int{1}, nil)}
		q := profileWith([]string{"T1", "T2"}, []string{"T1", "T2"}, map[int][]string{1: {"T1", "T2"}}, nil, newReach(), all)
		if got := q.confirmSet(MutantSite(1)); got != nil {
			t.Errorf("confirmSet = %v, want nil: it would be every test", got)
		}
	})
}

// A test may take longer in the run of the whole suite than alone (the state
// earlier tests left); its limit in a mutant run comes from the longer time.
func TestTestLimitUsesTheLongerOfSoloAndSuiteTime(t *testing.T) {
	r := newRanTests()
	r.handleLine([]byte("\x16=== RUN   TestSlowInSuite"))
	time.Sleep(60 * time.Millisecond)
	r.handleLine([]byte("\x16--- PASS: TestSlowInSuite (0.06s)"))
	if got := r.took["TestSlowInSuite"]; got < 60*time.Millisecond {
		t.Fatalf("time in the suite = %v, want at least 60ms", got)
	}

	opts := Options{TimeoutMin: time.Second, TimeoutCoefficient: 10}
	p := &Profile{
		times:      map[string]time.Duration{"TestSlowInSuite": time.Millisecond, "TestSlowAlone": 3 * time.Second},
		suiteTimes: map[string]time.Duration{"TestSlowInSuite": 2 * time.Second, "TestSlowAlone": time.Millisecond, "TestUnmeasured": time.Second},
	}
	limits := p.testLimits(opts)
	for name, want := range map[string]time.Duration{
		"TestSlowInSuite": 21 * time.Second,
		"TestSlowAlone":   31 * time.Second,
	} {
		if got, ok := limits(name); !ok || got != want {
			t.Errorf("limit of %s = %v, %v; want %v", name, got, ok, want)
		}
	}
	if _, ok := limits("TestUnmeasured"); ok {
		t.Error("a test that was not measured alone has a limit of its own")
	}
}

// Tests that paused or resumed ran in parallel, also when the marking could
// not see it (t.Parallel called from a helper): their sections are not used.
func TestBuildTestReachRefusesParallelTests(t *testing.T) {
	names := []string{"TestA", "TestB"}
	for _, line := range []string{"\x16=== PAUSE TestA", "\x16=== CONT  TestA"} {
		ran := ranOf(names)
		if buildTestReach(true, names, ran, logOf("TestA", "TestB")) == nil {
			t.Fatal("the sequential run is refused")
		}
		ran.handleLine([]byte(line))
		if buildTestReach(true, names, ran, logOf("TestA", "TestB")) != nil {
			t.Errorf("after %q the per-test reach is still used", line)
		}
	}
	// A subtest that runs in parallel stays inside its top-level test.
	ran := ranOf(names)
	ran.handleLine([]byte("\x16=== PAUSE TestA/sub"))
	if buildTestReach(true, names, ran, logOf("TestA", "TestB")) == nil {
		t.Error("a parallel subtest makes the per-test reach unusable")
	}
}
