// Package order is a fixture for gokaiju's end-to-end tests: the test that can
// detect the mutants of Total relies on state that an earlier test prepared in
// a package variable, so it fails when it runs alone.
package order

var items []int

// Fill appends the values to the package state.
func Fill(values ...int) { items = append(items, values...) }

// Total sums the package state.
//
// Every mutant below is detected only by TestTotal, which passes in the
// normal order (after TestFill) and fails alone (items is empty, the sum is 0
// instead of 6). A run narrowed to the tests that reached the mutant in
// isolation therefore cannot see it; the run of the whole suite does.
//
//	i < len(items)  CONDITIONALS_BOUNDARY < -> <=: KILLED (items[3] is out of range)
//	i < len(items)  CONDITIONALS_NEGATION < -> >=: KILLED (the sum is 0)
//	i++             INCREMENT_DECREMENT ++ -> --: KILLED (items[-1] is out of range)
//	s + items[i]    ARITHMETIC_BASE + -> -: KILLED (the sum is -6)
func Total() int {
	s := 0
	for i := 0; i < len(items); i++ {
		s = s + items[i]
	}
	return s
}
