package early

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// The normal order: two slow tests, a short one, a noisy one, then the two
// parallel tests, which only run after the sequential ones are done.

func TestSlowOne(t *testing.T) {
	Guard(1)
	time.Sleep(400 * time.Millisecond)
}

func TestSlowTwo(t *testing.T) {
	Guard(1)
	time.Sleep(400 * time.Millisecond)
}

// TestShort takes a few milliseconds. Guard(0) is the call the mutant of site 1
// never returns from; Gentle is the call the mutant of site 2 slows down.
func TestShort(t *testing.T) {
	if got := Guard(0); got != 0 {
		t.Fatalf("Guard(0) = %d", got)
	}
	Gentle(1)
}

// TestNoisy writes lines that look like the events of the testing package,
// when EARLY_NOISY is set: a test starting that never ends, and one that ends.
// They have no marker byte, so they are the test's own output and not events.
func TestNoisy(t *testing.T) {
	if os.Getenv("EARLY_NOISY") == "" {
		return
	}
	fmt.Println("=== RUN   TestShort")
	fmt.Println("=== RUN   TestGhost")
	fmt.Println("--- PASS: TestSlowOne (0.00s)")
	time.Sleep(600 * time.Millisecond)
}

func TestParA(t *testing.T) {
	t.Parallel()
	Parallel(1)
	time.Sleep(100 * time.Millisecond)
}

func TestParB(t *testing.T) {
	t.Parallel()
	time.Sleep(100 * time.Millisecond)
}
