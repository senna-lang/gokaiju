package manyrelocs

import "testing"

func TestAll(t *testing.T) {
	if Add0(1, 2) != 3 || Add0("a", "b") != "ab" {
		t.Error("Add0")
	}
	if Add1(1, 2) != 3 || Add1("a", "b") != "ab" {
		t.Error("Add1")
	}
	if Add2(1, 2) != 3 || Add2("a", "b") != "ab" {
		t.Error("Add2")
	}
	if Add3(1, 2) != 3 || Add3("a", "b") != "ab" {
		t.Error("Add3")
	}
	if Add4(1, 2) != 3 || Add4("a", "b") != "ab" {
		t.Error("Add4")
	}
	if Add5(1, 2) != 3 || Add5("a", "b") != "ab" {
		t.Error("Add5")
	}
	if Add6(1, 2) != 3 || Add6("a", "b") != "ab" {
		t.Error("Add6")
	}
	if Add7(1, 2) != 3 || Add7("a", "b") != "ab" {
		t.Error("Add7")
	}
	if Add8(1, 2) != 3 || Add8("a", "b") != "ab" {
		t.Error("Add8")
	}
	if Add9(1, 2) != 3 || Add9("a", "b") != "ab" {
		t.Error("Add9")
	}
	if Add10(1, 2) != 3 || Add10("a", "b") != "ab" {
		t.Error("Add10")
	}
	if Add11(1, 2) != 3 || Add11("a", "b") != "ab" {
		t.Error("Add11")
	}
}
