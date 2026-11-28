// Package crash is a fixture for gokaiju's end-to-end tests: one mutant makes
// the process exit with a failure in the middle of a test, so the test's
// cleanup never runs and its scratch directory stays behind. The directory
// must not reach the next mutant, whose test would fail on it and be reported
// as detecting a mutant it does not detect.
package crash

import "os"

// Check exits the process for a negative argument. The only test passes 3.
//
//	n < 0   CONDITIONALS_BOUNDARY < -> <=: LIVED (3 <= 0 is false, no exit)
//	n < 0   CONDITIONALS_NEGATION < -> >=: KILLED (3 >= 0 exits with status 1
//	        before TestCheck removes its directory)
func Check(n int) int {
	if n < 0 {
		os.Exit(1)
	}
	return n
}

// Double is only checked for 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED. Its test makes the same directory as
// TestCheck and fails when one is left over from a crashed run.
func Double(x int) int { return x * 2 }
