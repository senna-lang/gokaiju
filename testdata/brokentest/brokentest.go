// Package brokentest is a fixture for gokaiju's end-to-end tests: its test
// file does not compile, which is the user's error and not gokaiju's.
package brokentest

// Add adds two numbers.
func Add(a, b int) int { return a + b }
