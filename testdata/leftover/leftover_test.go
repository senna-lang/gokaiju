package leftover

import (
	"os"
	"testing"
)

// TestCache fails when cache.json exists and creates it when it does not. It
// passes in a fresh directory and leaves the file behind, on purpose.
func TestCache(t *testing.T) {
	if _, err := os.Stat("cache.json"); err == nil {
		t.Fatal("cache.json exists: left by an earlier run in this directory")
	}
	if err := os.WriteFile("cache.json", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestGolden writes out.golden when there is none and compares with it when
// there is.
func TestGolden(t *testing.T) {
	got := Render()
	want, err := os.ReadFile("out.golden")
	if err != nil {
		if err := os.WriteFile("out.golden", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if string(want) != got {
		t.Errorf("Render() = %q, golden file has %q", got, want)
	}
}

func TestAdd(t *testing.T) {
	if got := Add(2, 3); got != 5 {
		t.Errorf("Add(2, 3) = %d, want 5", got)
	}
}

func TestDoubleOfZero(t *testing.T) {
	if got := Double(0); got != 0 {
		t.Errorf("Double(0) = %d, want 0", got)
	}
}

func TestParityOfZero(t *testing.T) {
	if got := Parity(0); got != 0 {
		t.Errorf("Parity(0) = %d, want 0", got)
	}
}
