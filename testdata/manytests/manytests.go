// Package manytests is a fixture for gokaiju's end-to-end tests: it has so many
// tests, with such long names, that the list of them (`-test.list`) is far
// longer than the few kilobytes of output the runner keeps for error messages.
// Every test must be in the table of tests that reach each mutant, also the
// first ones.
package manytests

import "time"

// Count counts up to n, one millisecond per round, so that a loop that never
// ends can be stopped by the time limit.
//
// TestCountThree is the first test of the package, TestCountZero the last; the
// three hundred tests between them do not call Count.
//
//	i < n   CONDITIONALS_BOUNDARY < -> <=: KILLED. Count(3) is 4 (TestCountThree
//	        fails). Count(0) is 1 (TestCountZero fails).
//	i < n   CONDITIONALS_NEGATION < -> >=: KILLED by TestCountThree, which runs
//	        first and fails: Count(3) is 0. TestCountZero alone would never
//	        finish (0 >= 0 holds for ever as i grows). A table that lacks
//	        TestCountThree, because the long list of names was cut at its end,
//	        narrows the run to TestCountZero and the mutant is TIMED OUT.
func Count(n int) int {
	c, i := 0, 0
	for i < n {
		c += 1
		i += 1
		time.Sleep(time.Millisecond)
	}
	return c
}
