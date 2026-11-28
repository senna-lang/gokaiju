// Package argv0 is a fixture for gokaiju's end-to-end tests: one of its
// mutants is only visible when the test binary has the name `go test` gives
// it, <last element of the import path>.test, here "argv0.test". Code that
// looks at os.Args[0] this way exists in real projects (cobra has it).
package argv0

import (
	"os"
	"path/filepath"
)

// Args returns given, or the process arguments when given is nil and the
// process is not a `go test` binary.
//
// The first test passes a non-nil slice, the second passes nil and checks that
// no returned argument is a bare word (one that does not start with "-"):
// `go test` passes only -name=value flags to a test binary, so the arguments
// of a `go test` process never contain one.
//
//	given == nil  CONDITIONALS_NEGATION == -> !=: the condition becomes
//	              "given != nil && name != argv0.test". In a binary named
//	              argv0.test (what `go test` builds) the second part is false
//	              and nothing changes: LIVED. In a binary with another name it
//	              is true and the process arguments are returned for a
//	              non-nil given: KILLED. The expected verdict is the one
//	              `go test` would give, LIVED.
//	!= "argv0.test"  CONDITIONALS_NEGATION != -> ==: "given == nil && name ==
//	              argv0.test" returns the process arguments for nil. Under
//	              `go test` they are all flags, so the second test passes:
//	              LIVED. A binary given a test selection as two arguments
//	              (-test.run PATTERN) has a bare word among them and the
//	              second test fails: KILLED, which `go test` never reports.
func Args(given []string) []string {
	if given == nil && filepath.Base(os.Args[0]) != "argv0.test" {
		return os.Args[1:]
	}
	return given
}

// Total is checked by TestTotal(2, 3), where a-b differs from a+b.
// ARITHMETIC_BASE + -> -: KILLED.
func Total(a, b int) int { return a + b }
