package pipeline

// Responsibilities of this file: naming the test binaries the way `go test`
// does.
//
// Some code looks at filepath.Base(os.Args[0]) to tell a `go test` run from
// another (cobra does), and a mutant of such a condition is detected or not
// depending on the name. The binaries gokaiju builds must therefore have the
// name `go test` gives them, or their verdicts differ from the ones a plain
// `go test` of the mutated source gives. The rule is cmd/go's
// (load.Package.DefaultExecName in module mode, plus ".test"; see
// cmd/go/internal/test.testBinaryName).

import (
	"path"
	"strings"
)

// testBinaryName returns the file name `go test -c` gives the test binary of
// the package with the import path: its last element, or the one before it
// when the last is a major version suffix such as v2, plus ".test".
func testBinaryName(importPath string) string {
	_, elem := path.Split(importPath)
	if elem != importPath && isVersionElement(elem) {
		_, elem = path.Split(path.Dir(importPath))
	}
	return elem + ".test"
}

// isVersionElement reports whether s is a major version path element: v2, v3,
// v10, but not v0, v05 or v1 (cmd/go's isVersionElement).
func isVersionElement(s string) bool {
	if len(s) < 2 || s[0] != 'v' || s[1] == '0' || s[1] == '1' && len(s) == 2 {
		return false
	}
	return strings.Trim(s[1:], "0123456789") == ""
}
