package earlytimeout

import (
	"testing"
	"time"
)

// The normal order: two slow tests, one that waits, a short one.

func TestSlowA(t *testing.T) {
	Work(1)
	time.Sleep(900 * time.Millisecond)
}

func TestSlowB(t *testing.T) {
	Work(1)
	time.Sleep(900 * time.Millisecond)
}

func TestSettle(t *testing.T) {
	if got := Settle(1); got != 1 {
		t.Errorf("Settle(1) = %d, want 1", got)
	}
}

// TestShort takes a few milliseconds.
func TestShort(t *testing.T) {
	if got := Work(0); got != 0 {
		t.Errorf("Work(0) = %d, want 0", got)
	}
}
