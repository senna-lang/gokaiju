package schemata

import (
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

type mutantKey struct {
	line, column int
	typ          mutant.Type
}

func keyOf(m *mutant.Mutant) mutantKey { return mutantKey{m.Line, m.Column, m.Type} }

// Keep leaves a plan that embeds, switches and builds only the chosen mutants.
// Every second mutant is dropped, which splits the two mutants of a relational
// operator (boundary and negation share one embedded call): the dropped one
// must not come back under the number of another.
func TestKeepLeavesAPlanOfOnlyTheChosenMutants(t *testing.T) {
	p := loadShapes(t)
	ms := markers(t, p)
	all := len(p.Mutants)
	// The shapes verifyPlan has expectations about stay in.
	needed := map[int]bool{ms["mixed"]: true, ms["mulzero"]: true}

	want := map[mutantKey]bool{}
	split := false
	for i, m := range p.Mutants {
		if m.ID%2 == 1 || needed[m.Line] {
			want[keyOf(m)] = true
		}
		if i > 0 && p.Mutants[i-1].Line == m.Line && p.Mutants[i-1].Column == m.Column &&
			!needed[m.Line] && m.Mode == mutant.Embedded {
			split = true
		}
	}
	if !split {
		t.Fatal("precondition: no relational operator has one mutant kept and one dropped")
	}

	var dropped []*mutant.Mutant
	p.Keep(func(m *mutant.Mutant) bool {
		if want[keyOf(m)] {
			return true
		}
		dropped = append(dropped, m)
		return false
	})

	if len(p.Mutants) != len(want) || len(p.Mutants)+len(dropped) != all || len(dropped) == 0 {
		t.Fatalf("%d mutants kept and %d dropped of %d, want %d kept", len(p.Mutants), len(dropped), all, len(want))
	}
	for i, m := range p.Mutants {
		if m.ID != i+1 {
			t.Errorf("mutant %d of the plan has ID %d, want %d", i, m.ID, i+1)
		}
		if !want[keyOf(m)] {
			t.Errorf("%s (line %d) is in the plan but was not chosen", describe(m), m.Line)
		}
		if i > 0 && (p.Mutants[i-1].Line > m.Line || p.Mutants[i-1].Line == m.Line && p.Mutants[i-1].Column > m.Column) {
			t.Errorf("mutant %d is out of source order", m.ID)
		}
	}
	for _, m := range dropped {
		if m.Mode != mutant.Excluded {
			t.Errorf("dropped %s %s>%s (line %d) has mode %d, want Excluded", m.Type, m.Original, m.Replacement, m.Line, m.Mode)
		}
		if _, err := p.Single(m); err == nil {
			t.Errorf("Single still builds the dropped mutant on line %d", m.Line)
		}
	}

	verifyPlan(t, p, verification{notViable: []string{"mixed", "mulzero"}, moved: "mixed"})
}

func TestKeepNothingLeavesTheSourceAsItIs(t *testing.T) {
	p := loadShapes(t)
	p.Keep(func(*mutant.Mutant) bool { return false })
	if len(p.Mutants) != 0 {
		t.Fatalf("%d mutants left, want none", len(p.Mutants))
	}
	overlay, err := p.Schemata()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Pkg.files {
		if _, rewritten := overlay[f.path]; rewritten {
			t.Errorf("%s is rewritten although no mutant is left", f.path)
		}
	}
}

func TestKeepEverythingChangesNothing(t *testing.T) {
	p := loadShapes(t)
	before := make([]mutant.Mutant, len(p.Mutants))
	for i, m := range p.Mutants {
		before[i] = *m
	}
	p.Keep(func(*mutant.Mutant) bool { return true })
	if len(p.Mutants) != len(before) {
		t.Fatalf("%d mutants left, want %d", len(p.Mutants), len(before))
	}
	for i, m := range p.Mutants {
		if *m != before[i] {
			t.Errorf("mutant %d changed: %+v, was %+v", i+1, *m, before[i])
		}
	}
}
