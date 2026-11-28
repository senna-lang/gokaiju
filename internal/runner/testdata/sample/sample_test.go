package sample

import (
	"os"
	"os/exec"
	"testing"
)

func TestReached(t *testing.T) {
	if got := Reached(2, 3); got != 5 {
		t.Fatalf("Reached(2, 3) = %d, want 5", got)
	}
}

func TestA_Prepare(t *testing.T) { Prepare() }

// TestOrdered passes only after TestA_Prepare ran in the same process.
func TestOrdered(t *testing.T) {
	if !ready {
		t.Fatal("TestA_Prepare has not run")
	}
	if got := OnlyOrdered(1, 1); got != 2 {
		t.Fatalf("OnlyOrdered(1, 1) = %d, want 2", got)
	}
	if got := Shared(2, 2); got != 4 {
		t.Fatalf("Shared(2, 2) = %d, want 4", got)
	}
}

// TestLoose passes alone and checks nothing.
func TestLoose(t *testing.T) {
	Shared(2, 2)
	Unchecked(1, 1)
}

// TestLoop leaves a child and a grandchild behind when SAMPLE_SLEEP names a
// duration, so the runner tests can check that nothing outlives the run.
func TestLoop(t *testing.T) {
	if d := os.Getenv("SAMPLE_SLEEP"); d != "" {
		if err := exec.Command("sleep", d).Start(); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("sh", "-c", "sleep "+d+" & sleep "+d).Start(); err != nil {
			t.Fatal(err)
		}
	}
	if got := Count(3); got != 3 {
		t.Fatalf("Count(3) = %d, want 3", got)
	}
}
