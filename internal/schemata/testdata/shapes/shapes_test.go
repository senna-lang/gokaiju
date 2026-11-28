package shapes

import (
	"fmt"
	"sync"
	"testing"
)

func try(name string, f func() any) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("%s: panic %v\n", name, r)
		}
	}()
	fmt.Printf("%s: %v trace=%q\n", name, f(), Trace())
}

// TestDump prints the result of every function in a fixed order, so that two
// builds of the package can be compared by their output.
func TestDump(t *testing.T) {
	one := 1
	try("init", func() any { return Init })
	try("usek", func() any { return UseK() })
	try("untyped", func() any { return Untyped(4) })
	try("untypedfloat", func() any { return UntypedFloat(1.5) })
	try("named", func() any { return Named(9, 4) })
	try("generic", func() any { return Generic(3, 4) })
	try("genericf", func() any { return Generic(1.5, 2.0) })
	try("mixed", func() any { return Mixed(6, 2) })
	try("mixeds", func() any { return Mixed("a", "b") })
	try("nan", func() any { return NaN(1) })
	try("nannan", func() any { n := 0.0; return NaN(n / n) })
	try("nilcmp", func() any { return NilCmp(nil) })
	try("nilcmp2", func() any { return NilCmp(&one) })
	try("iface", func() any { return Iface(3, 3) })
	try("iface2", func() any { return Iface("x", 3) })
	try("loop", func() any { return Loop(5) })
	try("labeled", func() any { return Labeled(4) })
	try("loopguard", func() any { return Loop(1000) })
	try("labeledguard", func() any { return Labeled(1000) })
	try("spin", func() any { n := 99; return spin(&n) })
	try("sameline", func() any { return SameLine(5, 3) })
	try("nested", func() any { return Nested(2, 3, 4) })
	try("eval", func() any { return Eval() })
	try("multiline", func() any { return Multiline(2, 3) })
	try("constctx", func() any { return ConstCtx(5) })
	try("mulzero", func() any { return MulZero(5) })
	try("mapinc", func() any { m := map[string]int{}; MapInc(m); return m["a"] })
	try("cat", func() any { return Cat("a", "b") })
	try("strless", func() any { return StrLess("a", "b") })
	try("strless2", func() any { return StrLess("b", "b") })
	try("negate", func() any { return Negate(5) })
	try("constneg", func() any { return ConstNeg() })
	try("small", func() any { return Small(0) })
	try("mod", func() any { return Mod(7, 3) })
	try("div", func() any { return Div(7, 2) })
	try("typedbool", func() any { return Typed(2, 2) })
	try("shift", func() any { return Shift(3) })
	try("dec", func() any { return Dec(5) })
	try("pointer", func() any { n := 5; Pointer(&n); return n })
	try("slice", func() any { s := []int{1, 2, 3}; Slice(s, 0); return s })
	try("closure", func() any { return Closure(4) })
	try("pkgfunc", func() any { return PkgFunc(10) })
}

// TestConcurrent reaches the same mutation sites from many goroutines.
func TestConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				Untyped(j)
				Loop(3)
				Generic(1, 2)
			}
		}()
	}
	wg.Wait()
}
