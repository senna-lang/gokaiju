package subset

import (
	"os"
	"strings"
	"testing"
	"time"
)

// init appends one line "<mutant> <arguments>" to the file SUBSET_LOG names,
// so the tests can see which runs the runner made and in which form.
func init() {
	path := os.Getenv("SUBSET_LOG")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	f.WriteString(os.Getenv("GOKAIJU_MUTANT") + " " + strings.Join(os.Args[1:], " ") + "\n")
}

// The normal order is TestA, TestC, TestB. TestA leaves the state at 1, TestC
// puts it back to 0 and TestB needs 0: every one of them passes alone and the
// suite passes, but TestA and TestB without TestC between them fail.

func TestA(t *testing.T) {
	Everywhere(1, 1)
	Setup()
	Check(1, 1)
	if got := Detected(2, 3); got != 5 {
		t.Fatalf("Detected(2, 3) = %d, want 5", got)
	}
	if got := Pair(2, 3); got != 5 {
		t.Fatalf("Pair(2, 3) = %d, want 5", got)
	}
}

func TestC(t *testing.T) {
	Everywhere(1, 1)
	Pair(1, 1)
	Reset()
}

func TestB(t *testing.T) {
	Everywhere(1, 1)
	if Get() != 0 {
		t.Fatal("state 1 left by TestA")
	}
	Check(2, 2)
}

// TestSlow takes about 300 ms by itself: the measured time that the time limit
// of a run is made of.
func TestSlow(t *testing.T) {
	Everywhere(1, 1)
	time.Sleep(300 * time.Millisecond)
	if got := Slow(7); got != 7 {
		t.Fatalf("Slow(7) = %d", got)
	}
}

func TestHang(t *testing.T) {
	Everywhere(1, 1)
	if got := Hang(7); got != 7 {
		t.Fatalf("Hang(7) = %d", got)
	}
}

// TestBulk takes two seconds when SUBSET_BULK is set, which makes the whole
// suite much longer than the tests that reach a site.
func TestBulk(t *testing.T) {
	Everywhere(1, 1)
	if os.Getenv("SUBSET_BULK") != "" {
		time.Sleep(2 * time.Second)
	}
}
