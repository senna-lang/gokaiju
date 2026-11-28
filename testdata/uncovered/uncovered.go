// Package uncovered is a fixture for gokaiju's end-to-end tests: two of its
// functions are never called by any test, so their mutants are reached by
// nothing and must be NOT COVERED. The called functions have KILLED and LIVED
// mutants.
package uncovered

// Used is called with (2, 3), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Used(a, b int) int { return a + b }

// UsedCmp is called with 20 and 0, never with 10.
// CONDITIONALS_BOUNDARY > -> >=: LIVED.
// CONDITIONALS_NEGATION > -> <=: KILLED.
func UsedCmp(x int) bool { return x > 10 }

// Unused is never called. Its operators can be embedded.
// ARITHMETIC_BASE * -> /, + -> -, / -> *: NOT COVERED.
func Unused(a, b int) int { return a*b + a/b }

// UnusedConst is never called. Its mutant is a constant expression, built one
// by one only when its function is entered, so it is NOT COVERED without being
// built.
// ARITHMETIC_BASE * -> /: NOT COVERED.
func UnusedConst() int { return 7 * 24 }
