package order

import "testing"

// TestFill prepares the state TestTotal relies on; Go runs the tests of a file
// in source order.
func TestFill(t *testing.T) {
	Fill(1, 2, 3)
	if len(items) != 3 {
		t.Fatalf("len(items) = %d, want 3", len(items))
	}
}

// TestTotal depends on TestFill: alone it sees an empty items and fails.
func TestTotal(t *testing.T) {
	if got := Total(); got != 6 {
		t.Errorf("Total() = %d, want 6 (TestFill must have run before)", got)
	}
}
