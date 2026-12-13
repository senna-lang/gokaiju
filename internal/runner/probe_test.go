//go:build darwin || linux

package runner

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// mutantLine is one subset-fixture log line: the active mutant and the
// arguments of one run. An empty test list is the whole suite.
func mutantLine(id int, tests ...string) string {
	line := strconv.Itoa(id) + " " + allArgs
	if len(tests) == 0 {
		return line
	}
	return line + " -test.run=^(" + strings.Join(tests, "|") + ")$"
}

// testWithFastestProbe calls decide with the screen forced on. It is a test
// helper, not part of Test: production Test still dispatches on the build tag.
// Cases that call it exercise the screen in both builds. TestProbeBuildTagGatesTest
// calls Test and therefore follows the tag. Durations are written over the
// measured ones: ordering must not depend on how long the fixture slept.
func testWithFastestProbe(ctx context.Context, bin Binary, activeID int, site Site, tests []string, prof *Profile, opts Options) (mutant.Status, error) {
	return decide(ctx, bin, activeID, site, tests, prof, opts, true)
}

// A strictly faster later test is the one that runs first. TestC does not
// check Pair, so the probe passes, and the original set is then run whole:
// TestA still fails it, and that failure is trusted.
func TestProbeFasterLaterTestPassesThenOriginalPath(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	if !reflect.DeepEqual(tests, []string{"TestA", "TestC"}) {
		t.Fatalf("Route(3) = %v, want [TestA TestC]", tests)
	}
	order := slices.Clone(tests)
	prof.times["TestA"] = 20 * time.Millisecond
	prof.times["TestC"] = time.Millisecond

	rec := &AttemptRecorder{}
	got, err := testWithFastestProbe(context.Background(), bin, 3, Site{}, tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed", got, err)
	}
	if !slices.Equal(tests, order) {
		t.Fatalf("tests = %v, want %v unchanged", tests, order)
	}
	want := []string{
		mutantLine(3, "TestC"),
		mutantLine(3, "TestA", "TestC"),
		mutantLine(0, "TestA", "TestC"),
	}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 2, 0, 0, 1)
}

// The fastest test fails on its own. That nonzero exit is the verdict: the
// rest of the set is not run, and holds is not asked.
func TestProbeFailingFastestShortCircuits(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	order := slices.Clone(tests)
	prof.times["TestA"] = time.Millisecond
	prof.times["TestC"] = 20 * time.Millisecond

	rec := &AttemptRecorder{}
	got, err := testWithFastestProbe(context.Background(), bin, 3, Site{}, tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed", got, err)
	}
	if !slices.Equal(tests, order) {
		t.Fatalf("tests = %v, want %v unchanged", tests, order)
	}
	if got, want := subsetLog(t, log), []string{mutantLine(3, "TestA")}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q, want only the fastest test %q", got, want)
	}
	assertAttempts(t, rec, 1, 0, 0, 0)
}

// Equal solo times keep the earlier name in the route, which is listing order.
// TestA is that name and it fails, so the later test is not run.
func TestProbeTieKeepsListingOrder(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	if !reflect.DeepEqual(tests, []string{"TestA", "TestC"}) {
		t.Fatalf("Route(3) = %v, want [TestA TestC]", tests)
	}
	prof.times["TestA"] = 10 * time.Millisecond
	prof.times["TestC"] = 10 * time.Millisecond

	got, err := testWithFastestProbe(context.Background(), bin, 3, Site{}, tests, prof, Options{})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed", got, err)
	}
	if got, want := subsetLog(t, log), []string{mutantLine(3, "TestA")}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q, want the earlier tie %q", got, want)
	}
}

// A name with no solo time did not pass alone, or was not measured. The set
// is not screened, even if another name is measured and would be fastest.
func TestProbeUnmeasuredNameIsNotProbed(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	if _, ok := prof.times["TestA"]; !ok {
		t.Fatal("TestA was not measured")
	}
	delete(prof.times, "TestA")
	prof.times["TestC"] = time.Millisecond

	got, err := testWithFastestProbe(context.Background(), bin, 3, Site{}, tests, prof, Options{})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed", got, err)
	}
	want := []string{
		mutantLine(3, "TestA", "TestC"),
		mutantLine(0, "TestA", "TestC"),
	}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
}

// A set of one test is not screened. TestC passes mutant 3, so a probe that
// ran and continued would show TestC twice; the suite then kills the mutant.
func TestProbeSingletonIsNotProbed(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests := []string{"TestC"}
	prof.times["TestC"] = time.Millisecond

	rec := &AttemptRecorder{}
	got, err := testWithFastestProbe(context.Background(), bin, 3, Site{}, tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed by the whole suite", got, err)
	}
	want := []string{mutantLine(3, "TestC"), mutantLine(3)}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 1, 1, 0, 0)
}

// The tests that reach site 4 are every test, so worthNarrowing refuses the
// set. The screen does not run a solo test first.
func TestProbeWholeSuiteIsNotAProperSubset(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, covered := prof.Route(4)
	if !covered || len(tests) != len(prof.Tests()) {
		t.Fatalf("Route(4) = %v, %v; want every test", tests, covered)
	}
	got, err := testWithFastestProbe(context.Background(), bin, 4, Site{}, tests, prof, Options{})
	if err != nil || got != mutant.Lived {
		t.Fatalf("verdict = %s, %v; want Lived", got, err)
	}
	if got, want := subsetLog(t, log), []string{mutantLine(4)}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
}

// Test itself consults the build tag. testWithFastestProbe does not, so this is
// the check that the default build leaves the decision alone and the tagged
// build screens.
func TestProbeBuildTagGatesTest(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests, _ := prof.Route(3)
	prof.times["TestA"] = 20 * time.Millisecond
	prof.times["TestC"] = time.Millisecond

	got, err := Test(context.Background(), bin, 3, Site{}, tests, prof, Options{})
	if err != nil || got != mutant.Killed {
		t.Fatalf("verdict = %s, %v; want Killed", got, err)
	}
	set := mutantLine(3, "TestA", "TestC")
	check := mutantLine(0, "TestA", "TestC")
	want := []string{set, check}
	if fastestProbe {
		want = []string{mutantLine(3, "TestC"), set, check}
	}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("fastestProbe=%v runs = %q\nwant %q", fastestProbe, got, want)
	}
}

// A timeout of the fastest test is not a verdict. Mutant 6 makes monitored
// TestHang sleep; it is the fastest name on a proper multi-test route, so the
// screen runs it alone, the watcher stops it, and the original route runs
// unchanged. That route times out too, and the set passes without a mutant.
func TestProbeTimedOutFastestFallsBackToTheRoute(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests := []string{"TestC", "TestHang"}
	order := slices.Clone(tests)
	prof.times["TestC"] = 20 * time.Millisecond
	prof.times["TestHang"] = time.Millisecond
	prof.suiteTimes["TestHang"] = time.Millisecond

	rec := &AttemptRecorder{}
	opts := Options{Attempts: rec, TimeoutMin: 200 * time.Millisecond, TimeoutCoefficient: 1}
	got, err := testWithFastestProbe(context.Background(), bin, 6, Site{}, tests, prof, opts)
	if err != nil || got != mutant.TimedOut {
		t.Fatalf("verdict = %s, %v; want TimedOut", got, err)
	}
	if !slices.Equal(tests, order) {
		t.Fatalf("tests = %v, want %v unchanged", tests, order)
	}
	want := []string{
		mutantLine(6, "TestHang"),
		mutantLine(6, "TestC", "TestHang"),
		mutantLine(0, "TestC", "TestHang"),
	}
	if got := subsetLog(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("runs = %q\nwant   %q", got, want)
	}
	assertAttempts(t, rec, 2, 0, 0, 1)
}

// An already canceled context stops in the screen. The original route is not
// started: one attempt, and no log line for the multi-test set. Acquire may
// return before a process exists, so the probe line itself may be absent.
func TestProbeCanceledContextDoesNotLaunchAgain(t *testing.T) {
	bin, prof, log := subsetSetup(t)
	tests := []string{"TestA", "TestC"}
	prof.times["TestA"] = time.Millisecond
	prof.times["TestC"] = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := &AttemptRecorder{}
	got, err := testWithFastestProbe(ctx, bin, 3, Site{}, tests, prof, Options{Attempts: rec})
	if err != nil || got != mutant.TimedOut {
		t.Fatalf("verdict = %s, %v; want TimedOut", got, err)
	}
	for _, line := range subsetLog(t, log) {
		if line != mutantLine(3, "TestA") {
			t.Errorf("launch %q, want only the probe or nothing", line)
		}
	}
	assertAttempts(t, rec, 1, 0, 0, 0)
}
