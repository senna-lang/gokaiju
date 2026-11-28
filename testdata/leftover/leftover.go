// Package leftover is a fixture for gokaiju's end-to-end tests: its tests leave
// files in their working directory when they pass, and behave differently when
// those files are there. A copy of the module that a passing run has left
// files in is not the copy every other run starts from; lending it again would
// make the verdict depend on which copy a mutant happens to get (and so on the
// number of workers).
package leftover

import "fmt"

// Add is checked by TestAdd(2, 3), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Add(a, b int) int { return a + b }

// Double is only checked for x = 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED.
func Double(x int) int { return x * 2 }

// Parity is only checked for x = 0, where x*2 equals x%2.
// ARITHMETIC_BASE % -> *: LIVED.
func Parity(x int) int { return x % 2 }

// Render is compared with the golden file by TestGolden. In a fresh directory
// there is no golden file yet: the test writes it and passes whatever Render
// returns, so the mutant of this line is not detected: LIVED. With a golden
// file left by an earlier run the mutant changes the text and would be KILLED.
// ARITHMETIC_BASE + -> -: LIVED.
func Render() string { return fmt.Sprint(Add(2, 3) + Double(4)) }
