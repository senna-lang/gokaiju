// Package early is a tiny instrumented package for the runner tests of
// per-test time limits. Every function holds one hand-written mutation site.
package early

import "time"

// Guard has site 1. Every sequential test calls it with 1, where the mutant
// does nothing; TestShort calls it with 0, where the mutant never returns.
func Guard(x int) int { return hookGuard(x, 1) }

// Gentle has site 2: mutated, it takes 250 ms longer and returns the same.
func Gentle(x int) int {
	hookSleep(2, 250*time.Millisecond)
	return x
}

// Parallel has site 3: mutated, it takes 1.2 s longer and returns the same.
func Parallel(x int) int {
	hookSleep(3, 1200*time.Millisecond)
	return x
}
