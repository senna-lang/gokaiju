// Package earlytimeout is a fixture for gokaiju's end-to-end tests: the tests
// of the package take about 2 s together, and one short test of them loops for
// ever under one mutant. The time limit of the whole run (2 s + 10 times the
// time of the tests) is about 20 s; the short test alone has about 2 s. gokaiju
// must stop the run when the short test is over its own limit, not when the
// whole run is over its limit.
package earlytimeout

import "time"

// Work counts up to n, one millisecond per round, so that a loop that never
// ends can be stopped by a time limit. TestSlowA and TestSlowB call it with 1
// and do not check the result; TestShort calls it with 0 and checks it.
//
//	i < n   CONDITIONALS_BOUNDARY < -> <=: KILLED. Work(0) is 1 (TestShort
//	        fails).
//	i < n   CONDITIONALS_NEGATION < -> >=: TIMED OUT. Work(1) is 0 and the slow
//	        tests do not mind; Work(0) never returns (0 >= 0 holds as i grows),
//	        and TestShort is the one test that is stuck.
func Work(n int) int {
	c, i := 0, 0
	for i < n {
		c += 1
		i += 1
		time.Sleep(time.Millisecond)
	}
	return c
}

// settleStep is 100 ms, written without an operator so that it holds no mutant.
const settleStep = time.Duration(100000000)

// Settle waits 100 ms per round. TestSettle calls it with 1.
//
//	i < n   CONDITIONALS_BOUNDARY < -> <=: LIVED. A second round: the test takes
//	        twice as long as alone and finishes, within its limit.
//	i < n   CONDITIONALS_NEGATION < -> >=: LIVED. No round at all.
//
// A mutant that makes a test slower, but not endless, must not be stopped.
func Settle(n int) int {
	i := 0
	for i < n {
		i += 1
		time.Sleep(settleStep)
	}
	return n
}
