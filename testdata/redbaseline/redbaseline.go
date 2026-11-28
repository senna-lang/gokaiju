// Package redbaseline is a fixture for gokaiju's end-to-end tests: its test
// fails without any mutant, so gokaiju must stop before running mutants.
package redbaseline

// Add adds two numbers.
func Add(a, b int) int { return a + b }
