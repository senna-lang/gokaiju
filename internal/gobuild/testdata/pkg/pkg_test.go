package pkg

import "testing"

func TestAnswer(t *testing.T) {
	if Answer() != 1 {
		t.Fatalf("Answer() = %d, want 1", Answer())
	}
}
