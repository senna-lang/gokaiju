// Package constshapes holds constant expressions in the places and with the
// types that decide whether their mutants can be embedded. Lines ending in
// "// M:<name>" are looked up by the tests.
package constshapes

import (
	"fmt"
	"time"
)

type Level int

type Small uint8

type Pair struct{ A, B int }

// Embedded: the type is written in the declaration (float64).
var Ratio float64 = 1 + 2 // M:varfloat

// Embedded: a typed constant expression, the type is time.Duration.
var Wait = 10 * time.Second // M:duration

// Not embedded: constants and array lengths must be constant expressions.
const Size = 2 * 3 // M:constdecl

func UseSize() int { return Size }

func Ret() int { return -1 } // M:ret

func Named() Level { return 2 * 3 } // M:named

func Round() int { x := 7 / 2; return x } // M:round

func take(n int) int { return n * 10 }

func Arg() int { return take(4 + 1) } // M:arg

func Elems() []int { return []int{1 + 1, 2 * 3} } // M:elems

func Keyed() map[string]int { return map[string]int{"a": 1 + 1} } // M:keyed

func Field() Pair { return Pair{A: 3 * 2, B: 5 - 1} } // M:field

// Not embedded: 200+100 does not fit in a uint8.
func Overflow() Small { return 200 - 100 } // M:overflow

func OpAssign(n int) int { n += 2 * 3; return n } // M:opassign

func Cmp(x int) bool { return x > 2*3 } // M:cmp

// The untyped constant 1/2 is an integer division (0) before 0.5 is added.
func Mix() float64 { return 1/2 + 0.5 } // M:mix

// One constant expression with two operators: both are switched on the whole.
func Chain(x int) int { return x + 60*60*24 } // M:chain

func Narrow() float32 { return 0.1 + 0.2 } // M:narrow

func Truth() bool { return 1 < 2 } // M:truth

func Sleepy() time.Duration { return 10 * time.Second } // M:sleepy

func Twice() int { return 2*3 + 2*3 } // M:twice

// Not embedded: the expression takes the type parameter's type.
func Generic[T ~int](x T) T { return x + 2*3 } // M:generic

// Not embedded: untyped constants converted to an interface.
func Iface() any { return 1 + 2 } // M:iface

func Spr() string { return fmt.Sprint(1 + 2) } // M:spr

// Not embedded: a shift in a constant expression.
func Shifted() int { return 1<<3 + 1 } // M:shifted

func Arr() int { var a [2 * 3]int; return len(a) } // M:arr

func Case(x int) int {
	switch x {
	case 1 + 1: // M:case
		return 10
	}
	return 0
}

func Index(a []int) int { return a[1+1] } // M:index

func Local() int { const c = 3 * 4; return c } // M:local

// A unary plus and a conversion are allowed inside an embedded constant.
func Plus() int { return +2 * 3 } // M:plus

func Conv() int64 { return int64(3) * 2 } // M:conv

// Not embedded: the other operand is an interface.
func AnyEq(a any) bool { return a == 1+2 } // M:anyeq

func id[T any](x T) T { return x }

// Not embedded: an argument of a generic function, also when instantiated.
func Inst() int { return id[int](1 + 2) } // M:inst

// Embedded: the element takes the type of the field at its position.
func Positional() Pair { return Pair{1 + 2, 3} } // M:positional

type Loose struct {
	A int
	B any
}

// Embedded: the element takes the type of the field it names, not of another.
func Named2() Loose { return Loose{A: 1 + 2} } // M:loosefield

// Not embedded: a constant divisor. Its mutant 1-1 is a division by the
// constant zero, which the compiler rejects; at run time it would only panic.
func Divisor(x int) int { return x / (1 + 1) } // M:divisor

func Modulus(x int) int { return x % (2 * 3) } // M:modulus
