// Package sample is a tiny instrumented package for the runner tests. Every
// function holds one hand-written mutation site (hookAdd with the site's ID).
package sample

var ready bool

// Prepare sets the state that TestOrdered relies on.
func Prepare() { ready = true }

// Reached has site 1, checked by TestReached.
func Reached(a, b int) int { return hookAdd(a, b, 1) }

// Unreached has site 2 and probe 3; no test calls it.
func Unreached(a, b int) int {
	hookProbe(3)
	return hookAdd(a, b, 2)
}

// OnlyOrdered has site 3 and probe 2; only TestOrdered calls it, and that
// test cannot pass alone.
func OnlyOrdered(a, b int) int {
	hookProbe(2)
	return hookAdd(a, b, 3)
}

// Shared has site 4; TestLoose calls it without checking, TestOrdered checks.
func Shared(a, b int) int { return hookAdd(a, b, 4) }

// Unchecked has site 5 and probe 1; TestLoose calls it and nothing checks it.
func Unchecked(a, b int) int {
	hookProbe(1)
	return hookAdd(a, b, 5)
}

// Count has site 6. Mutated, the loop variable counts down and never ends.
func Count(n int) int {
	c := 0
	for i := 0; i < n; i = hookAdd(i, 1, 6) {
		c++
	}
	return c
}
