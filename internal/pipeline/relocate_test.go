package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/gobuild"
	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/runner"
)

// fakeLocator answers Locate from a table keyed by "file:line:col".
type fakeLocator map[string][]*mutant.Mutant

func (f fakeLocator) Locate(file string, line, col int) []*mutant.Mutant {
	return f[key(file, line, col)]
}

func key(file string, line, col int) string {
	return fmt.Sprintf("%s:%d:%d", file, line, col)
}

func embedded(id, line, col int, typ mutant.Type) *mutant.Mutant {
	return &mutant.Mutant{ID: id, File: "/a.go", Line: line, Column: col, Type: typ, Mode: mutant.Embedded}
}

func TestMoveToFallback(t *testing.T) {
	t.Run("moves the innermost operator only", func(t *testing.T) {
		inner := embedded(1, 1, 5, mutant.ArithmeticBase)
		outer := embedded(2, 1, 9, mutant.ArithmeticBase)
		loc := fakeLocator{key("/a.go", 1, 6): {inner, outer}}
		if err := moveToFallback(loc, []gobuild.CompileError{{File: "/a.go", Line: 1, Col: 6}}); err != nil {
			t.Fatal(err)
		}
		if inner.Mode != mutant.Fallback || outer.Mode != mutant.Embedded {
			t.Errorf("modes inner=%v outer=%v, want Fallback and Embedded", inner.Mode, outer.Mode)
		}
	})

	t.Run("moves both mutants of one operator token", func(t *testing.T) {
		boundary := embedded(1, 2, 7, mutant.ConditionalsBoundary)
		negation := embedded(2, 2, 7, mutant.ConditionalsNegation)
		loc := fakeLocator{key("/a.go", 2, 3): {boundary, negation}}
		if err := moveToFallback(loc, []gobuild.CompileError{{File: "/a.go", Line: 2, Col: 3}}); err != nil {
			t.Fatal(err)
		}
		if boundary.Mode != mutant.Fallback || negation.Mode != mutant.Fallback {
			t.Errorf("modes %v %v, want both Fallback", boundary.Mode, negation.Mode)
		}
	})

	t.Run("several errors in one round are all moved", func(t *testing.T) {
		a := embedded(1, 1, 1, mutant.ArithmeticBase)
		b := embedded(2, 2, 1, mutant.ArithmeticBase)
		loc := fakeLocator{key("/a.go", 1, 1): {a}, key("/a.go", 2, 1): {b}}
		err := moveToFallback(loc, []gobuild.CompileError{
			{File: "/a.go", Line: 1, Col: 1}, {File: "/a.go", Line: 2, Col: 1},
		})
		if err != nil || a.Mode != mutant.Fallback || b.Mode != mutant.Fallback {
			t.Fatalf("err=%v modes %v %v, want nil and both Fallback", err, a.Mode, b.Mode)
		}
	})

	t.Run("two errors in one mutant are not a problem", func(t *testing.T) {
		a := embedded(1, 1, 1, mutant.ArithmeticBase)
		loc := fakeLocator{key("/a.go", 1, 1): {a}, key("/a.go", 1, 2): {a}}
		err := moveToFallback(loc, []gobuild.CompileError{
			{File: "/a.go", Line: 1, Col: 1}, {File: "/a.go", Line: 1, Col: 2},
		})
		if err != nil || a.Mode != mutant.Fallback {
			t.Fatalf("err=%v mode %v, want nil and Fallback", err, a.Mode)
		}
	})

	t.Run("errors outside every mutant are returned, the others are moved", func(t *testing.T) {
		a := embedded(1, 1, 1, mutant.ArithmeticBase)
		loc := fakeLocator{key("/a.go", 1, 1): {a}}
		err := moveToFallback(loc, []gobuild.CompileError{
			{File: "/a.go", Line: 1, Col: 1, Msg: "ok"}, {File: "/a.go", Line: 9, Col: 9, Msg: "mystery"},
		})
		var un *unexplainedError
		if !errors.As(err, &un) || len(un.errs) != 1 || un.errs[0].Msg != "mystery" {
			t.Fatalf("err = %v, want an *unexplainedError with the one unexplained error", err)
		}
		if !strings.Contains(err.Error(), "/a.go:9:9: mystery") {
			t.Errorf("message %q does not give position and text", err)
		}
		if a.Mode != mutant.Fallback {
			t.Error("the explained error's mutant was not moved")
		}
	})

	t.Run("no errors moves nothing", func(t *testing.T) {
		if err := moveToFallback(fakeLocator{}, nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSiteOf(t *testing.T) {
	tests := []struct {
		name string
		m    *mutant.Mutant
		want runner.Site
	}{
		{"embedded: its own site", &mutant.Mutant{ID: 4, Mode: mutant.Embedded}, runner.MutantSite(4)},
		{"fallback with a probe: the probe", &mutant.Mutant{ID: 5, Mode: mutant.Fallback, Probe: 2}, runner.ProbeSite(2)},
		{"fallback outside any function: unknown", &mutant.Mutant{ID: 6, Mode: mutant.Fallback}, runner.Site{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := siteOf(tt.m); got != tt.want {
				t.Errorf("siteOf = %+v, want %+v", got, tt.want)
			}
		})
	}
}
