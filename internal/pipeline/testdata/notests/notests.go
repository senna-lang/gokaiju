// Package notests has no test files, so nothing can reach its mutants.
package notests

func Add(a, b int) int { return a + b }

func Str(a, b string) string { return a + b }
