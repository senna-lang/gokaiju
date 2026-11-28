package report

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

func mk(file string, line, col int, t mutant.Type, s mutant.Status) *mutant.Mutant {
	return &mutant.Mutant{File: file, Line: line, Column: col, Type: t, Status: s}
}

func mixed(dir string) []*mutant.Mutant {
	b := filepath.Join(dir, "sub", "b.go")
	a := filepath.Join(dir, "a.go")
	return []*mutant.Mutant{
		mk(b, 1, 1, mutant.ArithmeticBase, mutant.Killed),
		mk(a, 5, 3, mutant.ConditionalsNegation, mutant.Lived),
		mk(a, 5, 3, mutant.ConditionalsBoundary, mutant.Killed),
		mk(a, 5, 1, mutant.ConditionalsBoundary, mutant.Killed),
		mk(a, 2, 9, mutant.IncrementDecrement, mutant.NotCovered),
		mk(a, 1, 1, mutant.InvertNegatives, mutant.TimedOut),
		mk(b, 9, 9, mutant.ArithmeticBase, mutant.NotViable),
	}
}

func TestBuildCountsAndScores(t *testing.T) {
	r := Build("example.com/m", "/mod", mixed("/mod"), 1500*time.Millisecond)
	if r.MutantsKilled != 3 || r.MutantsLived != 1 || r.MutantsNotCovered != 1 || r.MutantsNotViable != 1 {
		t.Fatalf("counts: %+v", r)
	}
	if r.MutantsTotal != 5 { // killed + lived + not viable
		t.Errorf("total = %d, want 5", r.MutantsTotal)
	}
	if r.TestEfficacy != 75 { // 3/(3+1); timed out and not viable excluded
		t.Errorf("efficacy = %v, want 75", r.TestEfficacy)
	}
	if r.MutationsCoverage != 80 { // 4/(4+1)
		t.Errorf("coverage = %v, want 80", r.MutationsCoverage)
	}
	if r.ElapsedTime != 1.5 {
		t.Errorf("elapsed = %v", r.ElapsedTime)
	}
	want := Statistics{ArithmeticBase: 2, ConditionalsNegation: 1, ConditionalsBoundary: 2, IncrementDecrement: 1, InvertNegatives: 1}
	if r.MutatorStatistics != want {
		t.Errorf("stats = %+v", r.MutatorStatistics)
	}
}

func TestBuildZeroDenominators(t *testing.T) {
	ms := []*mutant.Mutant{
		mk("/mod/a.go", 1, 1, mutant.ArithmeticBase, mutant.TimedOut),
		mk("/mod/a.go", 2, 1, mutant.ArithmeticBase, mutant.NotViable),
		mk("/mod/a.go", 3, 1, mutant.ArithmeticBase, mutant.NotCovered),
	}
	r := Build("m", "/mod", ms, 0)
	if r.TestEfficacy != 0 || r.MutationsCoverage != 0 {
		t.Errorf("scores = %v, %v; want 0", r.TestEfficacy, r.MutationsCoverage)
	}
	empty := Build("m", "/mod", nil, 0)
	if empty.TestEfficacy != 0 || empty.Files == nil {
		t.Errorf("empty = %+v", empty)
	}
}

func TestBuildOrderAndRelativePaths(t *testing.T) {
	r := Build("m", "/mod", mixed("/mod"), 0)
	if len(r.Files) != 2 || r.Files[0].Filename != "a.go" || r.Files[1].Filename != "sub/b.go" {
		t.Fatalf("files = %+v", r.Files)
	}
	var got []string
	for _, m := range r.Files[0].Mutations {
		got = append(got, strings.Join([]string{m.Type, string(rune('0' + m.Line)), string(rune('0' + m.Column))}, ":"))
	}
	want := []string{
		"INVERT_NEGATIVES:1:1",
		"INCREMENT_DECREMENT:2:9",
		"CONDITIONALS_BOUNDARY:5:1",
		"CONDITIONALS_BOUNDARY:5:3",
		"CONDITIONALS_NEGATION:5:3",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestWriteFileJSONKeys(t *testing.T) {
	r := Build("example.com/m", "/mod", mixed("/mod"), time.Second)
	path := filepath.Join(t.TempDir(), "out.json")
	if err := r.WriteFile(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"go_module", "files", "test_efficacy", "mutations_coverage", "mutants_total",
		"mutants_killed", "mutants_lived", "mutants_not_viable", "mutants_not_covered", "elapsed_time", "mutator_statistics"} {
		if _, ok := top[k]; !ok {
			t.Errorf("missing key %q", k)
		}
	}
	var stats map[string]int
	if err := json.Unmarshal(top["mutator_statistics"], &stats); err != nil {
		t.Fatal(err)
	}
	if stats["arithmetic_base"] != 2 || stats["invert_negatives"] != 1 {
		t.Errorf("stats = %v", stats)
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(top["files"], &files); err != nil {
		t.Fatal(err)
	}
	var muts []map[string]any
	if err := json.Unmarshal(files[0]["mutations"], &muts); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"type", "status", "line", "column"} {
		if _, ok := muts[0][k]; !ok {
			t.Errorf("mutation missing key %q", k)
		}
	}
	if _, ok := files[0]["file_name"]; !ok {
		t.Error("file_name missing")
	}
}

func TestStatisticsOmitsZero(t *testing.T) {
	r := Build("m", "/mod", []*mutant.Mutant{mk("/mod/a.go", 1, 1, mutant.ArithmeticBase, mutant.Killed)}, 0)
	data, _ := json.Marshal(r.MutatorStatistics)
	if string(data) != `{"arithmetic_base":1}` {
		t.Errorf("stats json = %s", data)
	}
}

func TestSummaryLastLine(t *testing.T) {
	r := Build("m", "/mod", mixed("/mod"), time.Second)
	var buf bytes.Buffer
	Summary(&buf, r, 3, 2)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if last := lines[len(lines)-1]; last != "builds: 3 embedded + 2 fallback" {
		t.Errorf("last line = %q", last)
	}
	if !strings.Contains(buf.String(), "Timed out: 1, Not viable: 1") {
		t.Errorf("summary = %q", buf.String())
	}
}

func TestBuildScoresWhenLivedReachKilled(t *testing.T) {
	cases := []struct {
		name                       string
		killed, lived, notCovered  int
		wantEfficacy, wantCoverage float64
	}{
		{"killed equals lived", 1, 1, 0, 50, 100},
		{"nothing killed", 0, 2, 2, 0, 50},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var ms []*mutant.Mutant
			add := func(n int, s mutant.Status) {
				for i := 0; i < n; i++ {
					ms = append(ms, mk("/mod/a.go", len(ms)+1, 1, mutant.ArithmeticBase, s))
				}
			}
			add(c.killed, mutant.Killed)
			add(c.lived, mutant.Lived)
			add(c.notCovered, mutant.NotCovered)
			r := Build("m", "/mod", ms, 0)
			if r.TestEfficacy != c.wantEfficacy || r.MutationsCoverage != c.wantCoverage {
				t.Errorf("efficacy, coverage = %v, %v; want %v, %v",
					r.TestEfficacy, r.MutationsCoverage, c.wantEfficacy, c.wantCoverage)
			}
		})
	}
}

func TestSummaryLines(t *testing.T) {
	r := Build("m", "/mod", mixed("/mod"), 1500*time.Millisecond)
	var buf bytes.Buffer
	Summary(&buf, r, 3, 2)
	want := "Mutation testing completed in 1.5s\n" +
		"Killed: 3, Lived: 1, Not covered: 1\n" +
		"Timed out: 1, Not viable: 1\n" +
		"Test efficacy: 75.00%\n" +
		"Mutator coverage: 80.00%\n" +
		"builds: 3 embedded + 2 fallback\n"
	if buf.String() != want {
		t.Errorf("summary =\n%s\nwant\n%s", buf.String(), want)
	}
}
