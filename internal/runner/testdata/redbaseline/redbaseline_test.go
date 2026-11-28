package redbaseline

import "testing"

func TestPasses(t *testing.T) {}

func TestFails(t *testing.T) {
	if Value() != 2 {
		t.Fatal("Value() is not 2")
	}
}
