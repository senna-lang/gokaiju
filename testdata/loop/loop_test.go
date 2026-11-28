package loop

import (
	"os"
	"os/exec"
	"testing"
)

// TestMain starts a helper process that outlives the test binary unless
// gokaiju stops the whole process group of the run. The marker in its command
// line is what the end-to-end test looks for with pgrep. It must appear in no
// other command line, in particular not in gokaiju's own arguments.
//
// With LOOP_GO_HELPER set it also starts `go run sleeper.go`, which compiles a
// program that sleeps and runs it. The go command keeps its working directory
// (it holds the program's executable) until the program ends, so when the
// process group is killed the go command cannot remove it.
func TestMain(m *testing.M) {
	helper := exec.Command("sh", "-c", "sleep 600; : gokaiju-e2e-loop-helper")
	if err := helper.Start(); err != nil {
		os.Exit(1)
	}
	if os.Getenv("LOOP_GO_HELPER") != "" {
		if err := exec.Command("go", "run", "sleeper.go", "gokaiju-e2e-loop-helper").Start(); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

func TestCount(t *testing.T) {
	if got := Count(3); got != 3 {
		t.Errorf("Count(3) = %d, want 3", got)
	}
}

func TestDrain(t *testing.T) {
	if got := Drain(8); got != 4 {
		t.Errorf("Drain(8) = %d, want 4", got)
	}
}

func TestClamp(t *testing.T) {
	if Clamp(5, 3) != 3 || Clamp(1, 3) != 1 {
		t.Error("Clamp(5, 3) must be 3 and Clamp(1, 3) must be 1")
	}
}
