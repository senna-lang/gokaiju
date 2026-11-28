package uncovered

import "testing"

func TestUsed(t *testing.T) {
	if got := Used(2, 3); got != 5 {
		t.Errorf("Used(2, 3) = %d, want 5", got)
	}
}

func TestUsedCmp(t *testing.T) {
	if !UsedCmp(20) || UsedCmp(0) {
		t.Error("UsedCmp(20) must be true and UsedCmp(0) false")
	}
}
