package survivor

import (
	"os"
	"testing"
	"time"
)

func TestSetup(t *testing.T) {
	Prepare()
	Double(0)
	Parity(0)
	Flip(0)
	if !Above(20) || Above(0) {
		t.Error("Above(20) must be true and Above(0) false")
	}
	if scaled != 6 {
		t.Errorf("scaled = %d, want 6", scaled)
	}
	_ = noted
}

// TestOrder needs TestSetup to have run before it.
func TestOrder(t *testing.T) {
	if !prepared {
		t.Fatal("TestSetup has not run")
	}
	if got := Total(2, 3); got != 5 {
		t.Errorf("Total(2, 3) = %d, want 5", got)
	}
}

// TestHeavy takes a second. When SURVIVOR_LOG names a file it appends a line
// to it each time it runs, so that the end-to-end test can count the runs.
func TestHeavy(t *testing.T) {
	if path := os.Getenv("SURVIVOR_LOG"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString("heavy\n")
		f.Close()
	}
	time.Sleep(time.Second)
}
