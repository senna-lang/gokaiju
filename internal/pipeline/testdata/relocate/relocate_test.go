package relocate

import "testing"

func TestMixed(t *testing.T) {
	if Mixed(1, 2) != 3 || Mixed("a", "b") != "ab" {
		t.Error("Mixed must add numbers and concatenate strings")
	}
}

func TestPlain(t *testing.T) {
	if Plain(5, 3) != 2 {
		t.Error("Plain(5, 3) must be 2")
	}
}
