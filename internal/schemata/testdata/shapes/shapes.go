// Package shapes holds the code shapes the embedding has to keep compiling
// and behaving the same. Lines ending in "// M:<name>" are looked up by the
// tests.
package shapes

import "strings"

type MyInt int

type MyBool bool

type Num interface{ ~int | ~float64 }

var trace strings.Builder

// tr records that an operand was evaluated, then returns v.
func tr(name string, v int) int {
	trace.WriteString(name)
	return v
}

// Trace returns and clears the evaluation trace.
func Trace() string {
	s := trace.String()
	trace.Reset()
	return s
}

var base, step = 7, 3

// Init is a package-level initialiser that runs before any test function.
var Init = base + step // M:init

// K is a constant expression: its mutants can only be built one by one.
const K = 2 + 3 // M:constdecl

// S is a constant string concatenation: "a" - "b" can never compile.
const S = "a" + "b" // M:constcat

func UseK() int { return K * 2 } // M:usek

func Untyped(x int) int { return x + 1 } // M:untyped

func UntypedFloat(x float64) float64 { return 2.5 * x } // M:untypedfloat

func Named(a, b MyInt) MyInt { return a - b } // M:named

func Generic[T Num](a, b T) T { return a*b + a } // M:generic

func Mixed[T ~int | ~string](a, b T) T { return a + b } // M:mixed

func NaN(f float64) bool { return f < f } // M:nan

func NilCmp(p *int) bool { return p == nil } // M:nilcmp

func Iface(a any, b int) bool { return a != b } // M:iface

// spin reports whether a loop has run for too long; mutated loop counters
// (i-- instead of i++) would otherwise never end.
func spin(n *int) bool {
	*n += 1
	return *n > 100
}

func Loop(n int) int {
	s, g := 0, 0
	for i := 0; i < n; i++ { // M:loop
		if spin(&g) {
			return -1
		}
		s = s + i // M:loopsum
	}
	return s
}

func Labeled(n int) int {
	c, g := 0, 0
outer:
	for i := 0; i < n; i++ { // M:labeled
		for j := 0; j < n; j++ { // M:labeledinner
			if spin(&g) {
				return -1
			}
			c++        // M:labeledinc
			if j > i { // M:labeledif
				continue outer
			}
		}
	}
	return c
}

func SameLine(a, b int) int { return a + b - a*b } // M:sameline

func Nested(a, b, c int) int { return a + b*c } // M:nested

func Eval() int { return tr("a", 1) + tr("b", 2)*tr("c", 3) - tr("d", 4) } // M:eval

func Multiline(a, b int) int {
	return a + // M:multiline
		b
}

func ConstCtx(x int) int {
	const c = 3 * 4 // M:constlocal
	return x + c
}

func MulZero(x int) int { return x * 0 } // M:mulzero

func MapInc(m map[string]int) { m["a"]++ } // M:mapinc

func Cat(a, b string) string { return a + b } // M:cat

func StrLess(a, b string) bool { return a < b } // M:strless

func Negate(x int) int { return -x } // M:negate

func ConstNeg() int { return -1 } // M:constneg

func Small(x uint8) uint8 { return x - 1 } // M:small

func Mod(a, b int) int { return a % b } // M:mod

func Div(a, b float64) float64 { return a / b } // M:div

func Typed(a, b int) MyBool { return a < b } // M:typedbool

func Shift(n uint) int { return 1<<n + 2 } // M:shift

func Dec(x int) int {
	x-- // M:dec
	return x
}

func Pointer(p *int) {
	*p++ // M:pointer
}

func Slice(s []int, i int) {
	s[i+1]++ // M:slice
}

func Closure(n int) int {
	f := func(x int) int { return x * n } // M:closure
	return f(3)
}

var PkgFunc = func(x int) int { return x - 1 } // M:pkgfunc
