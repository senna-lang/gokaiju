package redbaseline

import "testing"

// TestAdd fails on purpose: 1+1 is not 3.
func TestAdd(t *testing.T) {
	if got := Add(1, 1); got != 3 {
		t.Errorf("Add(1, 1) = %d, want 3", got)
	}
}
