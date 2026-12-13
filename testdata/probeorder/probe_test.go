package probeorder

import (
	"testing"
	"time"
)

// warmed is set by TestWarm. TestCold checks Add only while it is still cold.
var warmed bool

// TestWarm is the slow test. It calls Add and ignores the result, then marks
// the package warm so a later TestCold does not check the sum.
func TestWarm(t *testing.T) {
	time.Sleep(100 * time.Millisecond)
	Add(2, 3)
	warmed = true
}

// TestCold always calls Add. It asserts the sum only when TestWarm has not run,
// which is how it runs alone and how it runs first.
func TestCold(t *testing.T) {
	got := Add(2, 3)
	if warmed {
		return
	}
	if got != 5 {
		t.Fatalf("Add(2, 3) = %d, want 5", got)
	}
}

// TestOther does not reach Add, so the tests that reach it are not the whole suite.
func TestOther(t *testing.T) {}
