// Package marked is a tiny instrumented package for the runner tests of the
// confirmation of survivors. Its binary marks every top-level test: each test
// starts with hookStartTest. Every function holds one hand-written mutation
// site.
package marked

var prepared bool

// Prepare is what TestNeeds relies on: it does not pass alone.
func Prepare() { prepared = true }

// Light has site 1: TestPrep calls it and checks nothing; TestNeeds, which
// fails alone, checks it.
func Light(a, b int) int { return hookAdd(a, b, 1) }

// Other has site 3: only TestOther reaches it and checks nothing.
func Other(a, b int) int { return hookAdd(a, b, 3) }

// Dual has site 6: TestOther calls it alone; TestState only in the state
// TestPrep left.
func Dual(a, b int) int { return hookAdd(a, b, 6) }

// Initial has site 7, reached by the package's initialisation, before any test.
func Initial(a, b int) int { return hookAdd(a, b, 7) }

var initialised = Initial(1, 1)
