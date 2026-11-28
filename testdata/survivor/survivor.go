// Package survivor is a fixture for gokaiju's end-to-end tests: a survivor of
// the tests that reach its site is confirmed by the tests that can matter to
// it, and not by the whole suite, which has a heavy test (one second) that
// reaches no site. The tests are, in order:
//
//   - TestSetup: light; prepares what TestOrder needs; reaches and checks some
//     sites, and leaves others unchecked.
//   - TestOrder: does not pass alone (it needs TestSetup to have run); the
//     only test that checks Total.
//   - TestHeavy: sleeps for a second and reaches no site.
package survivor

var prepared bool

// Prepare is what TestOrder relies on.
func Prepare() { prepared = true }

// Double is only checked for x = 0, where x/2 equals x*2.
// ARITHMETIC_BASE * -> /: LIVED.
func Double(x int) int { return x * 2 }

// Parity is only checked for x = 0, where x*2 equals x%2.
// ARITHMETIC_BASE % -> *: LIVED.
func Parity(x int) int { return x % 2 }

// Flip is only checked with 0, where -x equals +x.
// INVERT_NEGATIVES - -> +: LIVED.
func Flip(x int) int { return -x }

// Above is checked with 20 and 0, never with 10.
// CONDITIONALS_BOUNDARY > -> >=: LIVED.
// CONDITIONALS_NEGATION > -> <=: KILLED.
func Above(x int) bool { return x > 10 }

// Total is checked by TestOrder only, which does not pass alone: no test that
// passes alone reaches it, so the whole suite decides.
// ARITHMETIC_BASE + -> -: KILLED.
func Total(a, b int) int { return a + b }

// scaled and noted are set by the package's initialisation, before any test:
// the sites of Scale and Note are reached by every test, at its start.
var (
	scaled = Scale(3)
	noted  = Note(4)
)

// Scale is checked by TestSetup (scaled == 6).
// ARITHMETIC_BASE * -> /: KILLED.
func Scale(x int) int { return x * 2 }

// Note is not checked by any test.
// ARITHMETIC_BASE * -> /: LIVED.
func Note(x int) int { return x * 3 }
