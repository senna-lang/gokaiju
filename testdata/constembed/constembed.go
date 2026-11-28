// Package constembed is a fixture for gokaiju's end-to-end tests: every
// mutant sits in a constant expression. Where a constant is not required (a
// return value, an initialiser) the mutant is embedded in the shared test
// binary; in a const declaration and in an array length it must be built on
// its own. Each kind has one mutant that is detected and one that is not.
package constembed

import "time"

// NotFound is checked against -1.
// INVERT_NEGATIVES - -> + (+1): KILLED. Embedded: a return value.
func NotFound() int { return -1 }

// Sentinel is only checked to be non-zero, which +1 satisfies too.
// INVERT_NEGATIVES - -> + (+1): LIVED. Embedded.
func Sentinel() int { return -1 }

// Timeout is checked against 10s.
// ARITHMETIC_BASE * -> / (10 / time.Second = 0): KILLED. Embedded: a typed
// constant expression, its type time.Duration is written into the call.
func Timeout() time.Duration { return 10 * time.Second }

// Grace is only checked not to be negative, which 5s / 1s = 5ns satisfies.
// ARITHMETIC_BASE * -> / : LIVED. Embedded, typed.
func Grace() time.Duration { return 5 * time.Second }

// Pi2 is checked against 6.28. Untyped constants used as a float64.
// ARITHMETIC_BASE * -> / (3.14 / 2 = 1.57): KILLED. Embedded.
func Pi2() float64 { return 3.14 * 2 }

// Epsilon is only checked to be below 1; 1e-9 - 1e-9 = 0 is too.
// ARITHMETIC_BASE + -> - : LIVED. Embedded.
func Epsilon() float64 { return 1e-9 + 1e-9 }

// Middle is checked against 3: 7 / 2 is an integer division of untyped
// constants. ARITHMETIC_BASE / -> * (7 * 2 = 14): KILLED. Embedded: the
// compiler evaluates both expressions, so the rounding is the real one.
func Middle() int { x := 7 / 2; return x }

// retries is checked against 5.
// ARITHMETIC_BASE + -> - (3 - 2 = 1): KILLED. Not embeddable: a const
// declaration needs a constant, so this mutant is built on its own.
const retries = 3 + 2

func Retries() int { return retries }

// slack is only checked not to be negative; 10 - 10 = 0 is not.
// ARITHMETIC_BASE + -> - : LIVED. Built on its own.
const slack = 10 + 10

func Slack() int { return slack }

// Buffer is checked against 8.
// ARITHMETIC_BASE * -> / ([4 / 2]byte has length 2): KILLED. Not embeddable:
// an array length must be constant. Built on its own.
func Buffer() int {
	var b [4 * 2]byte
	return len(b)
}

// Spare is only checked not to be negative; [3 - 3]int has length 0.
// ARITHMETIC_BASE + -> - : LIVED. Built on its own.
func Spare() int {
	var s [3 + 3]int
	return len(s)
}
