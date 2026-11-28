package parallel

import "testing"

func TestAdd(t *testing.T) {
	t.Parallel()
	if got := Add(2, 3); got != 5 {
		t.Errorf("Add(2, 3) = %d, want 5", got)
	}
}

func TestDoubleOfZero(t *testing.T) {
	t.Parallel()
	if got := Double(0); got != 0 {
		t.Errorf("Double(0) = %d, want 0", got)
	}
}

func TestIsAdult(t *testing.T) {
	t.Parallel()
	if !IsAdult(20) || IsAdult(5) {
		t.Error("IsAdult(20) must be true and IsAdult(5) false")
	}
}

// TestParity is the one sequential test.
func TestParity(t *testing.T) {
	if got := Parity(3); got != 1 {
		t.Errorf("Parity(3) = %d, want 1", got)
	}
}
