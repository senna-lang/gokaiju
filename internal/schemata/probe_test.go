package schemata

// Probe placement around labels and else-if chains.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

const labelSource = `package p

// tbl is indexed with constants: an index must be a constant expression here,
// so its mutants stay Fallback.
var tbl = []int{1, 2, 3, 4}

func Parse(s string) int {
	if s == "" {
		goto fail
	}
	return len(s)
fail:
	return tbl[0+1] // M:fail
}

func Block(n int) int {
	if n < 0 {
		goto done
	}
	return n
done:
	{
		return tbl[1+1] // M:block
	}
}

func Loops(n int) int {
	c := 0
outer:
	for i := 0; i < tbl[1+2]; i++ { // M:loophdr
		for j := 0; j < 3; j++ {
			if j == 2 {
				continue outer
			}
			if i == 2 {
				break outer
			}
			c = c + tbl[1+1] // M:loopbody
		}
	}
	return c
}

func Switch(x int) int {
sw:
	switch x {
	case 1 + 1: // M:swcase
		if x > 0 {
			break sw
		}
		return 9
	}
	return x
}

func Selecting(ch chan int) int {
sel:
	select {
	case v := <-ch:
		if v > tbl[0+1] { // M:selbody
			break sel
		}
		return v
	}
	return 0
}

func Ranging(xs []int) int {
	c := 0
rng:
	for _, x := range xs[:2*2] { // M:rng
		if x > 2*1 {
			continue rng
		}
		c = c + x
	}
	return c
}
`

const labelTest = `package p

import (
	"fmt"
	"os"
	"testing"
)

func TestCall(t *testing.T) {
	calls := map[string]func(){
		"ParseEmpty": func() { Parse("") },
		"ParseOK":    func() { Parse("ab") },
		"BlockNeg":   func() { Block(-1) },
		"BlockPos":   func() { Block(1) },
	}
	calls[os.Getenv("CALL")]()
}

func TestDump(t *testing.T) {
	ch := make(chan int, 1)
	ch <- 5
	fmt.Println(Parse(""), Parse("ab"), Block(-1), Block(3), Loops(0), Switch(2), Switch(1), Selecting(ch), Ranging([]int{1, 2, 3, 4}))
}
`

func labelFixture(t *testing.T) (*Plan, string) {
	dir := writeModule(t, "1.25", map[string]string{"p.go": labelSource, "p_test.go": labelTest})
	p := loadOne(t, dir)
	bin := filepath.Join(t.TempDir(), "label.test")
	if moved := buildSchemata(t, p, bin); len(moved) != 0 {
		t.Fatalf("moved %v", describeAll(moved))
	}
	return p, bin
}

func fallbackProbe(t *testing.T, p *Plan, marker string) int {
	t.Helper()
	line := markers(t, p)[marker]
	for _, m := range mutantsOnLine(p, line) {
		if m.Mode == mutant.Fallback {
			return m.Probe
		}
	}
	t.Fatalf("no fallback mutant at %s", marker)
	return -1
}

// coverLines runs TestCall with CALL=call and returns the lines the binary
// recorded in GOKAIJU_COVER.
func coverLines(t *testing.T, bin, dir, call string) []string {
	t.Helper()
	cover := filepath.Join(t.TempDir(), "cover")
	run(t, bin, dir, []string{"-test.run", "^TestCall$"}, "CALL="+call, "GOKAIJU_COVER="+cover)
	data, _ := os.ReadFile(cover)
	return strings.Fields(string(data))
}

func hasProbe(lines []string, probe int) bool {
	want := mutant.CoverProbePrefix + strconv.Itoa(probe)
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func reached(t *testing.T, bin, dir, call string, probe int) bool {
	t.Helper()
	return hasProbe(coverLines(t, bin, dir, call), probe)
}

// A statement reached only by goto still records its probe: the probe goes
// after the label, not before it.
func TestProbeAfterLabelIsReachedByGoto(t *testing.T) {
	p, bin := labelFixture(t)
	for _, marker := range []string{"fail", "block"} {
		probe := fallbackProbe(t, p, marker)
		if probe == 0 {
			t.Fatalf("%s: Probe = 0, want a probe after the label", marker)
		}
		call := map[string][2]string{"fail": {"ParseEmpty", "ParseOK"}, "block": {"BlockNeg", "BlockPos"}}[marker]
		if !reached(t, bin, p.Pkg.Dir, call[0], probe) {
			t.Errorf("%s: probe %d not recorded when the label is reached by goto", marker, probe)
		}
		if reached(t, bin, p.Pkg.Dir, call[1], probe) {
			t.Errorf("%s: probe %d recorded without reaching the label", marker, probe)
		}
	}
}

// Statements labeled for break/continue keep their label on the statement, so
// mutants fixed to such a statement (its header, case expressions) count as
// always reached; statements in the body keep their own probes.
func TestProbeOfLabeledLoopsAndSwitches(t *testing.T) {
	p, _ := labelFixture(t)
	for _, marker := range []string{"loophdr", "swcase", "rng"} {
		if got := fallbackProbe(t, p, marker); got != 0 {
			t.Errorf("%s: Probe = %d, want 0 (the label stays on the statement)", marker, got)
		}
	}
	for _, marker := range []string{"loopbody", "selbody"} {
		if got := fallbackProbe(t, p, marker); got == 0 {
			t.Errorf("%s: Probe = 0, want the probe of its own statement", marker)
		}
	}
}

// break and continue on labels still compile after embedding and give the
// original results.
func TestLabeledStatementsKeepTheirMeaningWhenEmbedded(t *testing.T) {
	p, bin := labelFixture(t)
	tmp := t.TempDir()
	plain := filepath.Join(tmp, "plain.test")
	if out, err := goTestC(p.Pkg.Dir, nil, plain); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := dump(t, plain, p.Pkg.Dir)
	if got := dump(t, bin, p.Pkg.Dir); got != want {
		t.Errorf("embedded build differs from the original:\n--- original\n%s--- embedded\n%s", want, got)
	}
}
