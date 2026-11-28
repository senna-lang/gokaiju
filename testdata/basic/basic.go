// Package basic is a fixture for gokaiju's end-to-end tests: it has every
// mutation operator at least twice, each time with a mutant that the tests
// detect and one that they do not. The test file decides which is which; the
// comments on each function say why.
//
// No expression here is constant and no mutant fails to compile, so all of
// them can be embedded in the one test binary.
package basic

// Sum is checked by TestSum(2, 3), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Sum(a, b int) int { return a + b }

// Half is checked by TestHalf(4), where x*2 differs from x/2.
// ARITHMETIC_BASE / -> *: KILLED.
func Half(x int) int { return x / 2 }

// Double is only checked for x = 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED.
func Double(x int) int { return x * 2 }

// Parity is only checked for x = 0, where x*2 equals x%2.
// ARITHMETIC_BASE % -> *: LIVED.
func Parity(x int) int { return x % 2 }

// IsAdult is checked with 20 and 5, never with 18.
// CONDITIONALS_BOUNDARY >= -> >: LIVED (18 is the only input that differs).
// CONDITIONALS_NEGATION >= -> <: KILLED (every input differs).
func IsAdult(age int) bool { return age >= 18 }

// Below is checked with (1, 5), (9, 5) and the boundary (5, 5).
// CONDITIONALS_BOUNDARY < -> <=: KILLED (by the boundary case).
// CONDITIONALS_NEGATION < -> >=: KILLED.
func Below(x, limit int) bool { return x < limit }

// Max is only checked with equal arguments, where both branches return the
// same value, so the condition cannot be seen.
// CONDITIONALS_BOUNDARY > -> >=: LIVED.
// CONDITIONALS_NEGATION > -> <=: LIVED.
func Max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// IsZero is checked with 0 and 1.
// CONDITIONALS_NEGATION == -> !=: KILLED.
func IsZero(x int) bool { return x == 0 }

// Counter counts with Inc and Dec; the tests read the value back.
type Counter struct{ n int }

// Inc is checked by reading the value after two calls.
// INCREMENT_DECREMENT ++ -> --: KILLED.
func (c *Counter) Inc() { c.n++ }

// Dec is checked by reading the value after Inc, Inc, Dec.
// INCREMENT_DECREMENT -- -> ++: KILLED.
func (c *Counter) Dec() { c.n-- }

// Value returns the count.
func (c *Counter) Value() int { return c.n }

var hits int

// Hit is called by a test that never reads the count back.
// INCREMENT_DECREMENT ++ -> --: LIVED.
func Hit() { hits++ }

// Negate is checked with 3, where +x differs from -x.
// INVERT_NEGATIVES - -> +: KILLED.
func Negate(x int) int { return -x }

// Flip is only checked with 0, where -x equals +x.
// INVERT_NEGATIVES - -> +: LIVED.
func Flip(x int) int { return -x }
