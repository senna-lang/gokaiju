// Package probeorder is an isolated comparison fixture for the fastest-first
// screen. It is not part of the default product.
//
// Add is the only production function, and its only operator is the mutant.
// TestWarm and TestCold both reach it, alone and in the suite. Together they
// pass the mutant; TestCold alone does not.
package probeorder

// Add returns a + b.
// ARITHMETIC_BASE + -> -: LIVED on TestWarm+TestCold, KILLED by TestCold alone.
func Add(a, b int) int { return a + b }
