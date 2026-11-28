package marked

import (
	"os"
	"strings"
	"testing"
	"time"
)

// init appends one line "<mutant> <arguments>" to the file MARKED_LOG names,
// so the tests can see which runs the runner made.
func init() {
	path := os.Getenv("MARKED_LOG")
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

// The normal order: TestHeavy, TestPrep, TestState, TestOther, TestNeeds.

// TestHeavy takes a while and reaches no site.
func TestHeavy(t *testing.T) {
	hookStartTest(t.Name())
	time.Sleep(300 * time.Millisecond)
}

// TestPrep prepares the state TestNeeds and TestState rely on, and reaches
// site 1 without checking it.
func TestPrep(t *testing.T) {
	hookStartTest(t.Name())
	Prepare()
	Light(1, 1)
}

// TestState reaches site 6 and checks it only in the state TestPrep left: alone
// it reaches nothing.
func TestState(t *testing.T) {
	hookStartTest(t.Name())
	if prepared {
		if got := Dual(2, 3); got != 5 {
			t.Fatalf("Dual(2, 3) = %d, want 5", got)
		}
	}
}

// TestOther reaches sites 3 and 6 and checks neither.
func TestOther(t *testing.T) {
	hookStartTest(t.Name())
	Other(1, 1)
	Dual(1, 1)
}

// TestNeeds relies on TestPrep and does not pass alone, unless MARKED_FLAT is
// set. It checks site 1.
func TestNeeds(t *testing.T) {
	hookStartTest(t.Name())
	if !prepared && os.Getenv("MARKED_FLAT") == "" {
		t.Fatal("TestPrep has not run")
	}
	if got := Light(2, 3); got != 5 {
		t.Fatalf("Light(2, 3) = %d, want 5", got)
	}
}
