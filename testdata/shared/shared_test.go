package shared

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// scratch writes this process's PID to a file with a fixed name in the working
// directory, waits, and reads it back. When another test process runs in the
// same directory meanwhile, it overwrites or removes the file and the read
// does not give this PID back: the test fails without any mutant involved.
func scratch(t *testing.T) {
	t.Helper()
	const name = "scratch.tmp"
	want := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(name, []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	got, err := os.ReadFile(name)
	if err != nil || string(got) != want {
		t.Fatalf("scratch file was changed by another process: read %q (err %v), wrote %q", got, err, want)
	}
	os.Remove(name)
}

func TestAdd(t *testing.T) {
	scratch(t)
	if got := Add(2, 3); got != 5 {
		t.Errorf("Add(2, 3) = %d, want 5", got)
	}
}

func TestIsAdult(t *testing.T) {
	scratch(t)
	if !IsAdult(20) || IsAdult(5) {
		t.Error("IsAdult(20) must be true and IsAdult(5) false")
	}
}

func TestDoubleOfZero(t *testing.T) {
	scratch(t)
	if got := Double(0); got != 0 {
		t.Errorf("Double(0) = %d, want 0", got)
	}
}

func TestParityOfZero(t *testing.T) {
	scratch(t)
	if got := Parity(0); got != 0 {
		t.Errorf("Parity(0) = %d, want 0", got)
	}
}

func TestFlipOfZero(t *testing.T) {
	scratch(t)
	if got := Flip(0); got != 0 {
		t.Errorf("Flip(0) = %d, want 0", got)
	}
}
