package cwd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// exclusive writes this process's PID to a fixed file, waits, and reads it
// back. Another process that runs in the same directory meanwhile overwrites
// or removes the file and the test fails without any mutant.
func exclusive(t *testing.T) {
	t.Helper()
	want := strconv.Itoa(os.Getpid())
	if err := os.WriteFile("lock.txt", []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	got, err := os.ReadFile("lock.txt")
	if err != nil || string(got) != want {
		t.Fatalf("lock.txt was changed by another process: read %q (err %v), wrote %q", got, err, want)
	}
	os.Remove("lock.txt")
}

func TestExclusiveA(t *testing.T) { exclusive(t) }
func TestExclusiveB(t *testing.T) { exclusive(t) }
func TestExclusiveC(t *testing.T) { exclusive(t) }
func TestExclusiveD(t *testing.T) { exclusive(t) }

// TestWhere checks the working directory: the package directory ("sub/cwd")
// of a copy of the module, never the original module directory in CWD_ORIGINAL.
func TestWhere(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(wd) != "cwd" || filepath.Base(filepath.Dir(wd)) != "sub" {
		t.Errorf("working directory %s is not .../sub/cwd", wd)
	}
	if _, err := os.Stat(filepath.Join(wd, "..", "..", "go.mod")); err != nil {
		t.Errorf("the module root is not two levels up: %v", err)
	}
	if orig := os.Getenv("CWD_ORIGINAL"); orig != "" && filepath.Dir(filepath.Dir(wd)) == orig {
		t.Errorf("running in the original module %s, not in a copy", orig)
	}
}

// TestHang leaves a file behind and never ends, when CWD_HANG is set.
func TestHang(t *testing.T) {
	if os.Getenv("CWD_HANG") == "" {
		return
	}
	if err := os.WriteFile("debris.txt", []byte("left by a stopped run"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
}

// TestFresh fails when the debris of a stopped run is still there.
func TestFresh(t *testing.T) {
	if _, err := os.Stat("debris.txt"); err == nil {
		t.Fatal("debris.txt of an earlier, stopped run is still in the directory")
	}
}

// TestCrash leaves a file behind and exits with a failure without running any
// cleanup, when CWD_CRASH is set.
func TestCrash(t *testing.T) {
	if os.Getenv("CWD_CRASH") == "" {
		return
	}
	if err := os.WriteFile("debris.txt", []byte("left by a crashed run"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Exit(1)
}

// TestEnv checks the environment go test gives a test binary: PWD is the
// working directory, and when CWD_EXPECT_GO is set the go command found on
// PATH is that one.
func TestEnv(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	pwd, err := filepath.EvalSymlinks(os.Getenv("PWD"))
	if err != nil {
		t.Fatalf("PWD=%q: %v", os.Getenv("PWD"), err)
	}
	real, err := filepath.EvalSymlinks(wd)
	if err != nil {
		t.Fatal(err)
	}
	if pwd != real {
		t.Errorf("PWD = %s, want the working directory %s", pwd, real)
	}
	if want := os.Getenv("CWD_EXPECT_GO"); want != "" {
		got, err := exec.LookPath("go")
		if err != nil || got != want {
			t.Errorf("go on PATH = %q (%v), want %q", got, err, want)
		}
	}
}

// TestNoInstrumentation fails, when CWD_NO_INSTRUMENTATION is set, if the
// process has gokaiju's variable: it stands for a test that behaves
// differently in the instrumented binary than in a plain one.
func TestNoInstrumentation(t *testing.T) {
	if os.Getenv("CWD_NO_INSTRUMENTATION") == "" {
		return
	}
	if v, ok := os.LookupEnv("GOKAIJU_MUTANT"); ok {
		t.Fatalf("GOKAIJU_MUTANT=%q is set: running under gokaiju's instrumentation", v)
	}
}

// TestFail fails without touching anything, when CWD_FAIL is set: an ordinary
// test failure that leaves the working directory as it was.
func TestFail(t *testing.T) {
	if os.Getenv("CWD_FAIL") != "" {
		t.Fatal("failing on purpose")
	}
}

// TestLeave passes and leaves a file behind, when CWD_LEAVE is set.
func TestLeave(t *testing.T) {
	if os.Getenv("CWD_LEAVE") == "" {
		return
	}
	if err := os.WriteFile("left.txt", []byte("left by a passing run"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSpawnLate passes at once and leaves a process behind that writes a file
// a little later, when CWD_SPAWN is set. It stands for a child a test started
// and did not wait for.
func TestSpawnLate(t *testing.T) {
	if os.Getenv("CWD_SPAWN") == "" {
		return
	}
	if err := exec.Command("sh", "-c", "sleep 0.4; echo late > late.txt").Start(); err != nil {
		t.Fatal(err)
	}
}
