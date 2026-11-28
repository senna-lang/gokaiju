// Package shared is a fixture for gokaiju's end-to-end tests: every test of
// it uses a file with a fixed name in its working directory, so two test
// processes that run in the same directory at the same time break each
// other, mutant or not (see shared_test.go). gokaiju must give each process
// a directory of its own. Several mutants survive, so that several runs of
// the whole suite (the second look at a survivor) are in flight together.
package shared

// Add is checked by TestAdd(2, 3), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Add(a, b int) int { return a + b }

// IsAdult is checked with 20 and 5, never with 18.
// CONDITIONALS_BOUNDARY >= -> >: LIVED (18 is the only input that differs).
// CONDITIONALS_NEGATION >= -> <: KILLED.
func IsAdult(age int) bool { return age >= 18 }

// Double is only checked for x = 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED.
func Double(x int) int { return x * 2 }

// Parity is only checked for x = 0, where x*2 equals x%2.
// ARITHMETIC_BASE % -> *: LIVED.
func Parity(x int) int { return x % 2 }

// Flip is only checked with 0, where -x equals +x.
// INVERT_NEGATIVES - -> +: LIVED.
func Flip(x int) int { return -x }
