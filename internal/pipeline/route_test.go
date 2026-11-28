package pipeline

import (
	"reflect"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// fakeRouter maps IDs to (tests, reached).
type fakeRouter struct {
	mutants, probes map[int]routed
}

type routed struct {
	tests   []string
	reached bool
}

func (f fakeRouter) Route(id int) ([]string, bool) {
	r := f.mutants[id]
	return r.tests, r.reached
}

func (f fakeRouter) RouteProbe(id int) ([]string, bool) {
	r := f.probes[id]
	return r.tests, r.reached
}

func TestRoute(t *testing.T) {
	prof := fakeRouter{
		mutants: map[int]routed{1: {[]string{"TestA"}, true}, 2: {nil, true}, 3: {nil, false}},
		probes:  map[int]routed{7: {[]string{"TestB"}, true}, 8: {nil, false}},
	}
	tests := []struct {
		name      string
		m         *mutant.Mutant
		wantTests []string
		wantReach bool
	}{
		{"embedded reached by a test", &mutant.Mutant{ID: 1, Mode: mutant.Embedded}, []string{"TestA"}, true},
		{"embedded reached only in the full run", &mutant.Mutant{ID: 2, Mode: mutant.Embedded}, nil, true},
		{"embedded never reached", &mutant.Mutant{ID: 3, Mode: mutant.Embedded}, nil, false},
		{"fallback reached through its probe", &mutant.Mutant{ID: 4, Mode: mutant.Fallback, Probe: 7}, []string{"TestB"}, true},
		{"fallback whose function is never entered", &mutant.Mutant{ID: 5, Mode: mutant.Fallback, Probe: 8}, nil, false},
		{"fallback outside any function is always reached", &mutant.Mutant{ID: 6, Mode: mutant.Fallback}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reached := route(tt.m, prof)
			if reached != tt.wantReach || !reflect.DeepEqual(got, tt.wantTests) {
				t.Errorf("route = %v, %v; want %v, %v", got, reached, tt.wantTests, tt.wantReach)
			}
		})
	}
}
