// Package embedonly is a fixture for gokaiju's end-to-end tests: its test
// passes under `go test` but fails in the test binary gokaiju builds with the
// mutants embedded, because that binary runs with GOKAIJU_MUTANT in its
// environment. It stands for a test whose result depends on how the code is
// compiled (floating-point fusing, inlining, allocation counts).
package embedonly

// Add adds two numbers.
func Add(a, b int) int { return a + b }
