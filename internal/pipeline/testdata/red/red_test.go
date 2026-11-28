package red

import "testing"

func TestAdd(t *testing.T) {
	if Add(1, 1) != 3 {
		t.Error("fails on purpose")
	}
}
