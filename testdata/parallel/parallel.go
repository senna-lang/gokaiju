// Package parallel is a fixture for gokaiju's end-to-end tests: its tests call
// t.Parallel, so their binary cannot say which test reached what in the run of
// the whole suite and a survivor is confirmed by the whole suite, as before.
// The verdicts must not change.
package parallel

// Add is checked by TestAdd(2, 3), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Add(a, b int) int { return a + b }

// Double is only checked for x = 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED.
func Double(x int) int { return x * 2 }

// Parity is checked by a sequential test with 3, where x*2 differs from x%2.
// ARITHMETIC_BASE % -> *: KILLED.
func Parity(x int) int { return x % 2 }

// IsAdult is checked with 20 and 5, never with 18.
// CONDITIONALS_BOUNDARY >= -> >: LIVED.
// CONDITIONALS_NEGATION >= -> <: KILLED.
func IsAdult(age int) bool { return age >= 18 }
