package notviable

import "testing"

func TestJoin(t *testing.T) {
	if got := Join("a", "b"); got != "ab" {
		t.Errorf("Join = %q, want ab", got)
	}
}

func TestZero(t *testing.T) {
	if got := Zero(5); got != 0 {
		t.Errorf("Zero(5) = %d, want 0", got)
	}
}

func TestAdd(t *testing.T) {
	if got := Add(1, 2); got != 3 {
		t.Errorf("Add(1, 2) = %d, want 3", got)
	}
}

func TestScaleOfZero(t *testing.T) {
	if got := Scale(0); got != 0 {
		t.Errorf("Scale(0) = %d, want 0", got)
	}
}

func TestPositive(t *testing.T) {
	if !Positive(1) || Positive(-1) {
		t.Error("Positive(1) must be true and Positive(-1) false")
	}
}
