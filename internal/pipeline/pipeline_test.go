package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/runner"
	"github.com/senna-lang/gokaiju/internal/schemata"
)

func statuses(o *Outcome) map[int]string {
	got := map[int]string{}
	for _, f := range o.Report.Files {
		for _, m := range f.Mutations {
			got[m.Line] = m.Status
		}
	}
	return got
}

// The embedded form of Mixed's "a + b" does not compile. The pipeline must
// notice, move that mutant to Fallback, and still decide every mutant.
func TestRelocatesMutantsTheEmbeddedBuildRejects(t *testing.T) {
	pkgs, err := schemata.Load(".", []string{"./testdata/relocate"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := schemata.Analyze(pkgs[0])
	if err != nil {
		t.Fatal(err)
	}
	var mixed *mutant.Mutant
	for _, m := range plan.Mutants {
		if m.Line == 8 {
			mixed = m
		}
	}
	if mixed == nil || mixed.Mode != mutant.Embedded {
		t.Fatalf("precondition: Mixed's mutant must start Embedded, got %+v", mixed)
	}

	out, err := Run(context.Background(), []string{"./testdata/relocate"}, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	got := statuses(out)
	if got[8] != string(mutant.NotViable) || got[11] != string(mutant.Killed) {
		t.Errorf("statuses = %v, want line 8 NOT VIABLE and line 11 KILLED", got)
	}
	if out.EmbeddedBuilds != 1 || out.FallbackBuilds != 1 {
		t.Errorf("builds = %d embedded + %d fallback, want 1 + 1", out.EmbeddedBuilds, out.FallbackBuilds)
	}
}

func TestPackageWithoutTestsHasNothingCovered(t *testing.T) {
	out, err := Run(context.Background(), []string{"./testdata/notests"}, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	got := statuses(out)
	// Line 4 is int addition (NOT COVERED); line 6 is string addition, which
	// never compiles once mutated (NOT VIABLE) and is not built.
	if got[4] != string(mutant.NotCovered) || got[6] != string(mutant.NotViable) {
		t.Errorf("statuses = %v, want line 4 NOT COVERED and line 6 NOT VIABLE", got)
	}
	if out.EmbeddedBuilds != 0 || out.FallbackBuilds != 0 {
		t.Errorf("builds = %d + %d, want nothing built", out.EmbeddedBuilds, out.FallbackBuilds)
	}
}

func TestFailingBaselineStopsTheRun(t *testing.T) {
	_, err := Run(context.Background(), []string{"./testdata/red"}, Options{Workers: 2})
	if !errors.Is(err, runner.ErrBaselineFails) {
		t.Fatalf("err = %v, want ErrBaselineFails", err)
	}
}

func TestCancelledRunReturnsTheContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, []string{"./testdata/relocate"}, Options{Workers: 2}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestNoPackageMatchIsAnError(t *testing.T) {
	if _, err := Run(context.Background(), []string{"./testdata/does-not-exist"}, Options{}); err == nil {
		t.Fatal("want an error for a pattern that matches nothing")
	}
}

// Twelve mutants cannot be embedded. With the compiler's error limit lifted
// (-e) one failed round reports all of them, so the embedded build runs twice
// (the failed round and the one that works); at ten errors per round it would
// run three times.
func TestEmbeddedBuildIsRepeatedOnceForManyRejectedMutants(t *testing.T) {
	out, err := Run(context.Background(), []string{"./testdata/manyrelocs"}, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	if out.EmbeddedBuildRuns > 2 {
		t.Errorf("the embedded build ran %d times, want at most 2", out.EmbeddedBuildRuns)
	}
	notViable := 0
	for _, f := range out.Report.Files {
		for _, m := range f.Mutations {
			if m.Status == string(mutant.NotViable) {
				notViable++
			}
		}
	}
	if notViable != 12 {
		t.Errorf("%d mutants NOT VIABLE, want 12 (a - b does not compile for strings)", notViable)
	}
	if out.FallbackBuilds != 12 {
		t.Errorf("%d fallback builds, want 12", out.FallbackBuilds)
	}
}

// A package whose tests do not compile is not an internal error: the user
// gets the compiler's message.
func TestPackageThatDoesNotBuildIsReportedAsSuch(t *testing.T) {
	_, err := Run(context.Background(), []string{"../../testdata/brokentest"}, Options{Workers: 2})
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "internal error") {
		t.Errorf("a compile error of the user's package called an internal error: %v", err)
	}
	if !strings.Contains(err.Error(), "do not build") || !strings.Contains(err.Error(), "notDefinedAnywhere") {
		t.Errorf("err = %v, want it to say the package does not build and quote the compiler", err)
	}
}

// A suite that passes without mutants but fails in the instrumented binary is
// not a baseline failure: the tests are not red.
func TestFailureOnlyInTheInstrumentedBinaryIsNotABaselineFailure(t *testing.T) {
	_, err := Run(context.Background(), []string{"../../testdata/embedonly"}, Options{Workers: 2})
	if err == nil {
		t.Fatal("want an error")
	}
	if errors.Is(err, runner.ErrBaselineFails) {
		t.Errorf("err = %v, want it not to be a baseline failure", err)
	}
	if !strings.Contains(err.Error(), "tests pass") || !strings.Contains(err.Error(), "GOKAIJU_MUTANT") {
		t.Errorf("err = %v, want it to say the tests pass and quote the failing output", err)
	}
}

// Tests that make a file in their working directory and remove it again leave
// nothing behind, whatever the directory's modification time says: no copy is
// thrown away and no more copies are made than runs happen at once.
func TestCopiesAreReusedWhenTestsOnlyMakeAndRemoveFiles(t *testing.T) {
	out, err := Run(context.Background(), []string{"../../testdata/shared"}, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	if st := out.Sandbox; st.Discards != 0 || st.Copies > 2 {
		t.Errorf("Sandbox = %+v, want no discard and at most 2 copies (Workers)", st)
	}
}
