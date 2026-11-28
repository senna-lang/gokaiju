// Package loop is a fixture for gokaiju's end-to-end tests: some of its
// mutants turn a loop into an endless one and must be reported as TIMED OUT;
// the others finish and are KILLED or LIVED.
package loop

// Count counts to n.
//
//	i < n   CONDITIONALS_BOUNDARY < -> <=: KILLED (one more round: Count(3) = 4)
//	i < n   CONDITIONALS_NEGATION < -> >=: KILLED (no round: Count(3) = 0)
//	i++     INCREMENT_DECREMENT ++ -> --: TIMED OUT (i falls away from n, so
//	        i < n holds forever)
//	c++     INCREMENT_DECREMENT ++ -> --: KILLED (Count(3) = -3)
func Count(n int) int {
	c := 0
	for i := 0; i < n; i++ {
		c++
	}
	return c
}

// Drain halves n until it reaches zero and returns the number of rounds.
//
//	n > 0   CONDITIONALS_BOUNDARY > -> >=: TIMED OUT (0 >= 0 holds and halving
//	        0 gives 0, so the loop never ends)
//	n > 0   CONDITIONALS_NEGATION > -> <=: KILLED (no round: Drain(8) = 0)
//	steps++ INCREMENT_DECREMENT ++ -> --: KILLED (Drain(8) = -4)
func Drain(n int) int {
	steps := 0
	for n > 0 {
		n /= 2
		steps++
	}
	return steps
}

// Clamp does not loop. It is checked with (5, 3) and (1, 3), never with (3, 3).
//
//	x > max CONDITIONALS_BOUNDARY > -> >=: LIVED (only x == max differs, and
//	        then both branches return the same value)
//	x > max CONDITIONALS_NEGATION > -> <=: KILLED
func Clamp(x, max int) int {
	if x > max {
		return max
	}
	return x
}
