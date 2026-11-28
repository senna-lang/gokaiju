// Package relocate holds code whose embedded form does not compile, so the
// pipeline has to move its mutants to Fallback after the first build.
package relocate

// Mixed is generic over a set that contains a string type. The helper for
// arithmetic requires numbers, so a + b cannot be embedded; the mutant a - b
// does not compile either.
func Mixed[T ~int | ~string](a, b T) T { return a + b }

// Plain is an ordinary function whose mutant embeds fine.
func Plain(a, b int) int { return a - b }
