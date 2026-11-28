package pipeline

// Responsibilities of this file: the two small decisions of the pipeline that
// are independent of any build or process.
//
//   - moveToFallback turns compile errors of the embedded build into mode
//     changes: the embedded form that the compiler rejected is given up and
//     the mutant is built on its own instead. An error that no mutant explains
//     is reported to the caller, never hidden.
//   - route says which tests to run for a mutant and whether any test reached
//     it at all.

import (
	"fmt"
	"strings"

	"github.com/senna-lang/gokaiju/internal/gobuild"
	"github.com/senna-lang/gokaiju/internal/mutant"
)

// locator maps a position of the embedded source back to mutants
// (schemata.Plan.Locate).
type locator interface {
	Locate(file string, line, col int) []*mutant.Mutant
}

// unexplainedError is a compile error of the embedded build that no embedded
// mutant explains. It is not necessarily a bug of gokaiju: the package's own
// files may not compile.
type unexplainedError struct {
	errs []gobuild.CompileError
}

func (e *unexplainedError) Error() string { return formatCompileErrors(e.errs) }

// formatCompileErrors lists the errors one per line as "file:line:col: message".
func formatCompileErrors(errs []gobuild.CompileError) string {
	lines := make([]string, len(errs))
	for i, e := range errs {
		lines[i] = fmt.Sprintf("%s:%d:%d: %s", e.File, e.Line, e.Col, e.Msg)
	}
	return strings.Join(lines, "\n")
}

// moveToFallback gives up the embedded form of the mutant each compile error
// points at. An error is attributed to the innermost embedded expression at
// its position; the other mutant of the same operator token (a relational
// operator has two) shares that expression and moves with it. Errors that no
// mutant explains are returned together as an *unexplainedError, after the
// explained ones have been moved.
//
// A call with errors moves at least one mutant or returns an error, which is
// what makes the rebuild loop terminate: only Embedded mutants are ever
// located and a moved one is no longer Embedded.
func moveToFallback(loc locator, errs []gobuild.CompileError) error {
	var unexplained []gobuild.CompileError
	for _, e := range errs {
		hits := loc.Locate(e.File, e.Line, e.Col)
		if len(hits) == 0 {
			unexplained = append(unexplained, e)
			continue
		}
		inner := hits[0]
		for _, m := range hits {
			sameToken := m.File == inner.File && m.Line == inner.Line && m.Column == inner.Column
			if sameToken && m.Mode == mutant.Embedded {
				m.Mode = mutant.Fallback
			}
		}
	}
	if len(unexplained) > 0 {
		return &unexplainedError{errs: unexplained}
	}
	return nil
}

// router is what runner.Profile offers to find the tests of a mutant.
type router interface {
	Route(mutantID int) (tests []string, covered bool)
	RouteProbe(probeID int) (tests []string, covered bool)
}

// route returns the tests to run first for m and whether m was reached by any
// run without a mutant. A nil tests means the whole suite.
//
// An Embedded mutant is reached when its own site was. A Fallback mutant has
// no site in the binary; the probe placed immediately before the statement
// that contains it stands in for it (see mutant.Mutant.Probe), and a Fallback
// mutant outside any function (Probe 0) is initialised with the package, so it
// counts as reached.
func route(m *mutant.Mutant, prof router) (tests []string, reached bool) {
	switch {
	case m.Mode == mutant.Embedded:
		return prof.Route(m.ID)
	case m.Probe != 0:
		return prof.RouteProbe(m.Probe)
	default:
		return nil, true
	}
}
