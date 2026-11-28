// Package constexpr is a fixture for gokaiju's end-to-end tests: its only two
// mutants sit in const declarations, which cannot be switched at run time
// and are therefore built one by one. One is detected, the other is not.
package constexpr

// SecondsPerHour is checked against 3600.
// ARITHMETIC_BASE * -> / (60/60 = 1): KILLED. A constant declaration inside a
// function: the mutant is run only when the function is entered.
func SecondsPerHour() int {
	const seconds = 60 * 60
	return seconds
}

// timeout is a package-level constant, so its mutant belongs to no function.
const timeout = 30 + 30

// Timeout is only checked to be non-negative, which 30-30 = 0 satisfies too.
// ARITHMETIC_BASE + -> - (30-30 = 0): LIVED.
func Timeout() int { return timeout }
