package crash

import (
	"os"
	"testing"
)

// scratch makes a directory with a fixed name in the working directory and
// removes it when the test ends. It fails when the directory exists already.
func scratch(t *testing.T) {
	t.Helper()
	if err := os.Mkdir("out", 0o755); err != nil {
		t.Fatalf("out exists: left by an earlier run that crashed (%v)", err)
	}
	t.Cleanup(func() { os.RemoveAll("out") })
}

func TestCheck(t *testing.T) {
	scratch(t)
	if got := Check(3); got != 3 {
		t.Errorf("Check(3) = %d, want 3", got)
	}
}

func TestDouble(t *testing.T) {
	scratch(t)
	if got := Double(0); got != 0 {
		t.Errorf("Double(0) = %d, want 0", got)
	}
}
