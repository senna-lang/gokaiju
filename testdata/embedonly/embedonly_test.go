package embedonly

import (
	"os"
	"testing"
)

// TestPlain fails whenever gokaiju's variable is set, which only the
// instrumented binary has.
func TestPlain(t *testing.T) {
	if v, ok := os.LookupEnv("GOKAIJU_MUTANT"); ok {
		t.Fatalf("GOKAIJU_MUTANT=%q: this is not a plain test binary", v)
	}
	if Add(1, 2) != 3 {
		t.Error("Add(1, 2) != 3")
	}
}
