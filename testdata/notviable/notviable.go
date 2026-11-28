// Package notviable is a fixture for gokaiju's end-to-end tests: two of its
// mutants cannot compile, one of them known without building and one only
// after building. The others are detected or not by the tests; none of the
// two that fail to compile may count towards the scores.
package notviable

// Join concatenates strings.
// ARITHMETIC_BASE + -> -: NOT VIABLE. "a - b" on strings never compiles, so
// gokaiju does not even build it.
func Join(a, b string) string { return a + b }

// Zero multiplies by a constant zero.
// ARITHMETIC_BASE * -> /: NOT VIABLE. "x / 0" is a compile error (division by
// zero) that only the compiler can report, so it is built and rejected.
func Zero(x int) int { return x * 0 }

// Add is checked by TestAdd(1, 2), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Add(a, b int) int { return a + b }

// Scale is only checked for x = 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED.
func Scale(x int) int { return x * 2 }

// Positive is checked with 1 and -1, never with 0.
// CONDITIONALS_BOUNDARY > -> >=: LIVED (0 is the only input that differs).
// CONDITIONALS_NEGATION > -> <=: KILLED.
func Positive(x int) bool { return x > 0 }
