// Package report turns the verdicts of all mutants of a module into the
// gremlins-compatible JSON report and a human readable summary.
//
// Counting follows gremlins' internal/report/report.go:
//   - test_efficacy       = killed / (killed + lived) * 100
//   - mutations_coverage  = (killed + lived) / (killed + lived + not covered) * 100
//   - mutants_total       = killed + lived + not viable
//
// TIMED OUT and NOT VIABLE mutants are in neither score denominator, and a
// zero denominator gives 0. mutator_statistics counts mutants per operator and
// omits operators with no mutants.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// Result has the same JSON shape as gremlins' OutputResult.
type Result struct {
	GoModule          string     `json:"go_module"`
	Files             []File     `json:"files"`
	TestEfficacy      float64    `json:"test_efficacy"`
	MutationsCoverage float64    `json:"mutations_coverage"`
	MutantsTotal      int        `json:"mutants_total"`
	MutantsKilled     int        `json:"mutants_killed"`
	MutantsLived      int        `json:"mutants_lived"`
	MutantsNotViable  int        `json:"mutants_not_viable"`
	MutantsNotCovered int        `json:"mutants_not_covered"`
	ElapsedTime       float64    `json:"elapsed_time"`
	MutatorStatistics Statistics `json:"mutator_statistics"`
}

// File is one source file and its mutations.
type File struct {
	Filename  string     `json:"file_name"`
	Mutations []Mutation `json:"mutations"`
}

// Mutation is one mutant's verdict.
type Mutation struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Statistics counts mutants per operator; zero counts are omitted from JSON.
type Statistics struct {
	ArithmeticBase       int `json:"arithmetic_base,omitempty"`
	ConditionalsNegation int `json:"conditionals_negation,omitempty"`
	ConditionalsBoundary int `json:"conditionals_boundary,omitempty"`
	IncrementDecrement   int `json:"increment_decrement,omitempty"`
	InvertNegatives      int `json:"invert_negatives,omitempty"`
}

// Build aggregates mutants into a Result. file_name is relative to moduleDir
// with forward slashes; files are sorted by name, mutations by line, column
// and type.
func Build(module, moduleDir string, mutants []*mutant.Mutant, elapsed time.Duration) Result {
	r := Result{GoModule: module, ElapsedTime: elapsed.Seconds()}
	byFile := map[string][]Mutation{}
	var killed, lived, notCovered, notViable int
	for _, m := range mutants {
		name := relName(moduleDir, m.File)
		byFile[name] = append(byFile[name], Mutation{
			Type: string(m.Type), Status: string(m.Status), Line: m.Line, Column: m.Column,
		})
		switch m.Status {
		case mutant.Killed:
			killed++
		case mutant.Lived:
			lived++
		case mutant.NotCovered:
			notCovered++
		case mutant.NotViable:
			notViable++
		}
		switch m.Type {
		case mutant.ArithmeticBase:
			r.MutatorStatistics.ArithmeticBase++
		case mutant.ConditionalsNegation:
			r.MutatorStatistics.ConditionalsNegation++
		case mutant.ConditionalsBoundary:
			r.MutatorStatistics.ConditionalsBoundary++
		case mutant.IncrementDecrement:
			r.MutatorStatistics.IncrementDecrement++
		case mutant.InvertNegatives:
			r.MutatorStatistics.InvertNegatives++
		}
	}

	r.Files = make([]File, 0, len(byFile))
	for name, ms := range byFile {
		sort.SliceStable(ms, func(i, j int) bool {
			a, b := ms[i], ms[j]
			if a.Line != b.Line {
				return a.Line < b.Line
			}
			if a.Column != b.Column {
				return a.Column < b.Column
			}
			return a.Type < b.Type
		})
		r.Files = append(r.Files, File{Filename: name, Mutations: ms})
	}
	sort.Slice(r.Files, func(i, j int) bool { return r.Files[i].Filename < r.Files[j].Filename })

	if killed+lived > 0 {
		r.TestEfficacy = float64(killed) / float64(killed+lived) * 100
		r.MutationsCoverage = float64(killed+lived) / float64(killed+lived+notCovered) * 100
	}
	r.MutantsKilled, r.MutantsLived = killed, lived
	r.MutantsNotCovered, r.MutantsNotViable = notCovered, notViable
	r.MutantsTotal = killed + lived + notViable
	return r
}

func relName(moduleDir, file string) string {
	rel, err := filepath.Rel(moduleDir, file)
	if err != nil {
		rel = file
	}
	return filepath.ToSlash(rel)
}

// WriteFile writes the result as JSON to path.
func (r Result) WriteFile(path string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// Summary writes a human readable summary to w. The last line reports how
// many test binaries were built per mode.
func Summary(w io.Writer, r Result, embeddedBuilds, fallbackBuilds int) {
	timedOut := 0
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			if m.Status == string(mutant.TimedOut) {
				timedOut++
			}
		}
	}
	fmt.Fprintf(w, "Mutation testing completed in %s\n", time.Duration(r.ElapsedTime*float64(time.Second)).Round(time.Millisecond))
	fmt.Fprintf(w, "Killed: %d, Lived: %d, Not covered: %d\n", r.MutantsKilled, r.MutantsLived, r.MutantsNotCovered)
	fmt.Fprintf(w, "Timed out: %d, Not viable: %d\n", timedOut, r.MutantsNotViable)
	fmt.Fprintf(w, "Test efficacy: %.2f%%\n", r.TestEfficacy)
	fmt.Fprintf(w, "Mutator coverage: %.2f%%\n", r.MutationsCoverage)
	fmt.Fprintf(w, "builds: %d embedded + %d fallback\n", embeddedBuilds, fallbackBuilds)
}
