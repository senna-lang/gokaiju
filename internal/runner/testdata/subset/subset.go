// Package subset is a tiny instrumented package for the runner tests of
// narrowed test sets, slow mutants and the choice between a narrowed and a
// whole-suite run. Every function holds one hand-written mutation site.
package subset

import "time"

var state int

// Setup and Reset change the state TestB depends on.
func Setup() { state = 1 }
func Reset() { state = 0 }

// Get returns the state.
func Get() int { return state }

// Check has site 1. Only TestA and TestB reach it and nothing checks it.
func Check(a, b int) int { return hookAdd(a, b, 1) }

// Detected has site 2. Only TestA reaches it and checks it.
func Detected(a, b int) int { return hookAdd(a, b, 2) }

// Pair has site 3. TestA checks it and TestC calls it, so the tests that reach
// it are {TestA, TestC}, a set that passes without a mutant.
func Pair(a, b int) int { return hookAdd(a, b, 3) }

// Everywhere has site 4. Every test reaches it and nothing checks it.
func Everywhere(a, b int) int { return hookAdd(a, b, 4) }

// Slow has site 5: mutated, it takes 1.5 s longer and returns the same.
func Slow(x int) int {
	hookSleep(5, 1500*time.Millisecond)
	return x
}

// Hang has site 6: mutated, it sleeps for an hour.
func Hang(x int) int {
	hookSleep(6, time.Hour)
	return x
}
