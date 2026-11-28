package constshapes

import (
	"fmt"
	"testing"
)

// TestDump prints the result of every function, so that two builds of the
// package can be compared by their output.
func TestDump(t *testing.T) {
	fmt.Println("varfloat", Ratio)
	fmt.Println("duration", Wait)
	fmt.Println("usesize", UseSize())
	fmt.Println("ret", Ret())
	fmt.Println("named", Named())
	fmt.Println("round", Round())
	fmt.Println("arg", Arg())
	fmt.Println("elems", Elems())
	fmt.Println("keyed", Keyed())
	fmt.Println("field", Field())
	fmt.Println("overflow", Overflow())
	fmt.Println("opassign", OpAssign(1))
	fmt.Println("cmp", Cmp(5), Cmp(6), Cmp(7))
	fmt.Println("mix", Mix())
	fmt.Println("chain", Chain(1))
	fmt.Println("narrow", Narrow())
	fmt.Println("truth", Truth())
	fmt.Println("sleepy", Sleepy())
	fmt.Println("twice", Twice())
	fmt.Println("generic", Generic(1))
	fmt.Println("iface", Iface())
	fmt.Println("spr", Spr())
	fmt.Println("shifted", Shifted())
	fmt.Println("arr", Arr())
	fmt.Println("case", Case(2), Case(0))
	fmt.Println("index", Index([]int{5, 6, 7}))
	fmt.Println("local", Local())
	fmt.Println("plus", Plus())
	fmt.Println("conv", Conv())
	fmt.Println("anyeq", AnyEq(3), AnyEq(-1), AnyEq("x"))
	fmt.Println("inst", Inst())
	fmt.Println("positional", Positional())
	fmt.Println("loosefield", Named2())
	fmt.Println("divisor", Divisor(7))
	fmt.Println("modulus", Modulus(7))
}
