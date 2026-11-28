package basic

import "testing"

func TestSum(t *testing.T) {
	if got := Sum(2, 3); got != 5 {
		t.Errorf("Sum(2, 3) = %d, want 5", got)
	}
}

func TestHalf(t *testing.T) {
	if got := Half(4); got != 2 {
		t.Errorf("Half(4) = %d, want 2", got)
	}
}

func TestDoubleOfZero(t *testing.T) {
	if got := Double(0); got != 0 {
		t.Errorf("Double(0) = %d, want 0", got)
	}
}

func TestParityOfZero(t *testing.T) {
	if got := Parity(0); got != 0 {
		t.Errorf("Parity(0) = %d, want 0", got)
	}
}

func TestIsAdult(t *testing.T) {
	if !IsAdult(20) || IsAdult(5) {
		t.Error("IsAdult(20) must be true and IsAdult(5) false")
	}
}

func TestBelow(t *testing.T) {
	if !Below(1, 5) || Below(9, 5) || Below(5, 5) {
		t.Error("Below must hold for (1, 5) only")
	}
}

func TestMaxOfEqual(t *testing.T) {
	if got := Max(2, 2); got != 2 {
		t.Errorf("Max(2, 2) = %d, want 2", got)
	}
}

func TestIsZero(t *testing.T) {
	if !IsZero(0) || IsZero(1) {
		t.Error("IsZero(0) must be true and IsZero(1) false")
	}
}

func TestCounter(t *testing.T) {
	var c Counter
	c.Inc()
	c.Inc()
	if c.Value() != 2 {
		t.Errorf("after Inc, Inc: %d, want 2", c.Value())
	}
	c.Dec()
	if c.Value() != 1 {
		t.Errorf("after Inc, Inc, Dec: %d, want 1", c.Value())
	}
}

func TestHit(t *testing.T) {
	Hit()
}

func TestNegate(t *testing.T) {
	if got := Negate(3); got != -3 {
		t.Errorf("Negate(3) = %d, want -3", got)
	}
}

func TestFlipOfZero(t *testing.T) {
	if got := Flip(0); got != 0 {
		t.Errorf("Flip(0) = %d, want 0", got)
	}
}
