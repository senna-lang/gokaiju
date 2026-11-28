// This file arbitrates verdicts the tools disagree on by running the real
// tests: one mutant is applied to its source file through a go build overlay
// (the source tree is not written), and `go test` runs three times. It is
// split into pure decisions (which mutants, which verdict, how to count) and
// the code that mutates source and starts go test.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Verdicts of an arbitration besides KILLED and LIVED.
const (
	notViable = "NOT VIABLE"
	timedOut  = "TIMED OUT"
	unstable  = "UNSTABLE"
)

// Outcome is the result of one `go test` run.
type Outcome string

const (
	outcomePass  Outcome = "PASS"
	outcomeFail  Outcome = "FAIL"
	outcomeBuild Outcome = "BUILD" // the package did not compile
	// outcomeTimeout means go test hit its time limit (oracle mode only).
	outcomeTimeout Outcome = "TIMEOUT"
)

// arbitrationRuns is how many times a disputed mutant is tested.
const arbitrationRuns = 3

// Candidate is a mutant on which gokaiju and at least one other tool gave a
// different KILLED/LIVED verdict.
type Candidate struct {
	Key       key
	Reference string            // gokaiju's status
	Others    map[string]string // KILLED/LIVED status of every other tool that decided
}

// Arbitration is a candidate with the verdict of the real tests.
type Arbitration struct {
	Candidate
	Verdict string
	Runs    []Outcome
	History []Outcome
}

// candidates lists the mutants to arbitrate: the reference and some other tool
// both decided (KILLED/LIVED) and they differ. A mutant several tools differ
// on appears once.
func candidates(ref mutantSet, others []namedSet) []Candidate {
	byKey := map[key]*Candidate{}
	for _, o := range others {
		for k, os := range o.set.Status {
			rs, ok := ref.Status[k]
			if !ok || !decided(rs) || !decided(os) || rs == os {
				continue
			}
			if byKey[k] == nil {
				byKey[k] = &Candidate{Key: k, Reference: rs, Others: map[string]string{}}
			}
		}
	}
	// A tool that agrees with the reference on a contested mutant is still
	// judged against the arbitration.
	for k, c := range byKey {
		for _, o := range others {
			if os, ok := o.set.Status[k]; ok && decided(os) {
				c.Others[o.name] = os
			}
		}
	}
	var out []Candidate
	for _, c := range byKey {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return lessKey(out[i].Key, out[j].Key) })
	return out
}

// decide turns the outcomes of one or more sets of runs into a verdict: all
// failing is KILLED, all passing is LIVED, a compile error is NOT VIABLE, a time
// limit hit is TIMED OUT, anything else, including no outcomes at all, is
// UNSTABLE. The sets are read in order and never joined, so a later set such as
// earlier history can only add disagreement.
func decide(sets ...[]Outcome) string {
	var first Outcome
	seen := false
	for _, runs := range sets {
		for _, r := range runs {
			if !seen {
				first, seen = r, true
			} else if r != first {
				return unstable
			}
		}
	}
	if !seen {
		return unstable
	}
	switch first {
	case outcomeFail:
		return "KILLED"
	case outcomePass:
		return "LIVED"
	case outcomeBuild:
		return notViable
	case outcomeTimeout:
		return timedOut
	}
	return unstable
}

// Summary counts arbitrations the way compare.sh reports them.
type Summary struct {
	Arbitrated int
	Unstable   int
	// OtherWrong counts, per tool, the arbitrated mutants where the tool gave
	// a KILLED/LIVED status that differs from the verdict.
	OtherWrong map[string]int
	// Mismatches counts stable verdicts that gokaiju did not give.
	Mismatches int
}

func (s Summary) OtherWrongTotal() int {
	n := 0
	for _, c := range s.OtherWrong {
		n += c
	}
	return n
}

func summarize(arbs []Arbitration) Summary {
	s := Summary{Arbitrated: len(arbs), OtherWrong: map[string]int{}}
	for _, a := range arbs {
		if a.Verdict == unstable {
			s.Unstable++
			continue
		}
		if a.Reference != a.Verdict {
			s.Mismatches++
		}
		for name, st := range a.Others {
			if st != a.Verdict {
				s.OtherWrong[name]++
			}
		}
	}
	return s
}

// replacements is gremlins' mutation table, as in the spec.
var replacements = map[string]map[string]string{
	"ARITHMETIC_BASE":       {"+": "-", "-": "+", "*": "/", "/": "*", "%": "*"},
	"CONDITIONALS_BOUNDARY": {"<": "<=", "<=": "<", ">": ">=", ">=": ">"},
	"CONDITIONALS_NEGATION": {"==": "!=", "!=": "==", "<": ">=", "<=": ">", ">": "<=", ">=": "<"},
	"INCREMENT_DECREMENT":   {"++": "--", "--": "++"},
	"INVERT_NEGATIVES":      {"-": "+"},
}

type opKind int

const (
	kindBinary opKind = iota
	kindUnary
	kindIncDec
)

// kindOf says which syntax each mutation type applies to.
var kindOf = map[string]opKind{
	"ARITHMETIC_BASE":       kindBinary,
	"CONDITIONALS_BOUNDARY": kindBinary,
	"CONDITIONALS_NEGATION": kindBinary,
	"INCREMENT_DECREMENT":   kindIncDec,
	"INVERT_NEGATIVES":      kindUnary,
}

// mutate returns src with the operator of the given type at the 1-based
// line and byte column replaced. It fails when there is no operator of the
// right syntax there or the table has no replacement for it.
func mutate(filename string, src []byte, line, col int, typ string) ([]byte, error) {
	table, ok := replacements[typ]
	if !ok {
		return nil, fmt.Errorf("unknown mutation type %q", typ)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	offset := -1
	var op token.Token
	ast.Inspect(f, func(n ast.Node) bool {
		var pos token.Pos
		var tok token.Token
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if kindOf[typ] != kindBinary {
				return true
			}
			pos, tok = x.OpPos, x.Op
		case *ast.UnaryExpr:
			if kindOf[typ] != kindUnary {
				return true
			}
			pos, tok = x.OpPos, x.Op
		case *ast.IncDecStmt:
			if kindOf[typ] != kindIncDec {
				return true
			}
			pos, tok = x.TokPos, x.Tok
		default:
			return true
		}
		if p := fset.Position(pos); p.Line == line && p.Column == col {
			offset, op = p.Offset, tok
		}
		return true
	})
	if offset < 0 {
		return nil, fmt.Errorf("%s:%d:%d: no operator for %s", filename, line, col, typ)
	}
	from := op.String()
	to, ok := table[from]
	if !ok {
		return nil, fmt.Errorf("%s:%d:%d: %s has no replacement for %q", filename, line, col, typ, from)
	}
	if offset+len(from) > len(src) || string(src[offset:offset+len(from)]) != from {
		return nil, fmt.Errorf("%s:%d:%d: source does not contain %q at the operator position", filename, line, col, from)
	}
	return replaceToken(filename, src, offset, from, to, line, col)
}

type tokLit struct {
	tok token.Token
	lit string
	off int
}

// scanTokens lists the tokens of src, including the semicolons the scanner
// inserts. ok is false when the scanner reported an error.
func scanTokens(src []byte) (toks []tokLit, ok bool) {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	ok = true
	s.Init(file, src, func(token.Position, string) { ok = false }, 0)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return toks, ok
		}
		toks = append(toks, tokLit{tok, lit, file.Offset(pos)})
	}
}

// replaceToken swaps the operator `from` at offset for `to`. A replacement
// that would join a neighbouring token (a "+" after "+", "/" before "*" and so
// on) gets a space on the side where it touches; the result must scan as the
// original token stream with only that operator changed.
func replaceToken(filename string, src []byte, offset int, from, to string, line, col int) ([]byte, error) {
	orig, _ := scanTokens(src)
	repl, ok := scanTokens([]byte(to))
	if !ok || len(repl) == 0 {
		return nil, fmt.Errorf("%s:%d:%d: %q is not a token", filename, line, col, to)
	}
	want := make([]tokLit, len(orig))
	copy(want, orig)
	found := false
	for i := range want {
		if want[i].off == offset {
			want[i].tok, want[i].lit, found = repl[0].tok, repl[0].lit, true
		}
	}
	if !found {
		return nil, fmt.Errorf("%s:%d:%d: no token at the operator position", filename, line, col)
	}
	end := offset + len(from)
	for _, pad := range [][2]string{{"", ""}, {" ", ""}, {"", " "}, {" ", " "}} {
		out := make([]byte, 0, len(src)+len(to)+2)
		out = append(out, src[:offset]...)
		out = append(out, pad[0]...)
		out = append(out, to...)
		out = append(out, pad[1]...)
		out = append(out, src[end:]...)
		got, ok := scanTokens(out)
		if ok && sameTokens(got, want) {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s:%d:%d: replacing %q with %q changes the neighbouring tokens", filename, line, col, from, to)
}

// sameTokens compares kinds and literals; offsets differ once a space is added.
func sameTokens(a, b []tokLit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].tok != b[i].tok || a[i].lit != b[i].lit {
			return false
		}
	}
	return true
}

// testRunner runs `go test -count=1 -failfast <pkg>` in dir with the overlay
// file (none when empty) and says how it ended. An error means go test could
// not be started.
type testRunner func(dir, pkg, overlay string) (Outcome, error)

// runnerFactory makes a testRunner that gives go test a time limit; zero
// means no limit.
type runnerFactory func(timeout time.Duration) testRunner

// applyError says a reported mutation cannot be applied to the source.
type applyError struct{ err error }

func (e *applyError) Error() string { return e.err.Error() }
func (e *applyError) Unwrap() error { return e.err }

// arbitrate applies one candidate's mutation through an overlay and tests it
// n times. A compile error is final after the first run. A mutation that
// cannot be applied is an *applyError.
func arbitrate(c Candidate, dir, pkg string, run testRunner, n int) (Arbitration, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return Arbitration{}, err
	}
	srcPath := filepath.Join(absDir, filepath.FromSlash(c.Key.File))
	src, err := os.ReadFile(srcPath)
	if err != nil {
		return Arbitration{}, err
	}
	mutated, err := mutate(srcPath, src, c.Key.Line, c.Key.Column, c.Key.Type)
	if err != nil {
		return Arbitration{}, &applyError{fmt.Errorf("arbitrating %s: %w", c.Key, err)}
	}
	tmp, err := os.MkdirTemp("", "benchcmp-overlay-")
	if err != nil {
		return Arbitration{}, err
	}
	defer os.RemoveAll(tmp)
	mutatedPath := filepath.Join(tmp, filepath.Base(srcPath))
	if err := os.WriteFile(mutatedPath, mutated, 0o644); err != nil {
		return Arbitration{}, err
	}
	overlay := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlay, []byte(fmt.Sprintf(`{"Replace":{%q:%q}}`, srcPath, mutatedPath)), 0o644); err != nil {
		return Arbitration{}, err
	}

	a := Arbitration{Candidate: c}
	for i := 0; i < n; i++ {
		o, err := run(absDir, pkg, overlay)
		if err != nil {
			return Arbitration{}, fmt.Errorf("arbitrating %s: %w", c.Key, err)
		}
		a.Runs = append(a.Runs, o)
		if o == outcomeBuild {
			break
		}
	}
	a.Verdict = decide(a.Runs)
	return a, nil
}

// newGoTest returns the testRunner that starts the real go command. With a
// timeout it adds -timeout (whole seconds) and, as a backstop, kills the whole
// process group a minute after the limit.
func newGoTest(timeout time.Duration) testRunner {
	return func(dir, pkg, overlay string) (Outcome, error) {
		args := []string{"test"}
		if overlay != "" {
			args = append(args, "-overlay="+overlay)
		}
		args = append(args, suiteFlags(timeout)...)
		args = append(args, pkg)
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			return "", err
		}
		var killed atomic.Bool
		if timeout > 0 {
			t := time.AfterFunc(timeout+time.Minute, func() {
				killed.Store(true)
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			})
			defer t.Stop()
		}
		err := cmd.Wait()
		if killed.Load() {
			return outcomeTimeout, nil
		}
		if err == nil {
			return outcomePass, nil
		}
		if _, ok := err.(*exec.ExitError); !ok {
			return "", err
		}
		o, cerr := classifyFailure(out.String())
		if cerr != nil {
			return "", fmt.Errorf("go test %s: %w", pkg, cerr)
		}
		return o, nil
	}
}

var (
	reBuildFailed = regexp.MustCompile(`(?m)^FAIL\t.*\[(build|setup) failed\]$`)
	reCompileLoc  = regexp.MustCompile(`(?m)^\S+\.go:\d+:\d+: `)
	reTimedOut    = regexp.MustCompile(`(?m)^panic: test timed out after `)
	reSignal      = regexp.MustCompile(`(?m)^signal: `)
	reTestsRan    = regexp.MustCompile(`(?m)^(--- FAIL|FAIL\t\S+\t[0-9.]+s$)`)
)

// classifyFailure says what the output of a `go test` that exited non-zero
// shows. Only output that proves it counts: a compile error (a package
// failure line with a file:line:col message), go test's own time limit, or a
// run that began and failed (a `--- FAIL` line, or the package result line
// with the elapsed time that only exists once the test binary ran). Anything
// else (a missing package, a bad toolchain or overlay, a link error, a test
// binary killed by a signal) says nothing about the mutant and is an error
// that carries the end of the output.
func classifyFailure(out string) (Outcome, error) {
	switch {
	case reBuildFailed.MatchString(out) && reCompileLoc.MatchString(out):
		return outcomeBuild, nil
	case reBuildFailed.MatchString(out):
		// no compiler message
	case reTimedOut.MatchString(out):
		return outcomeTimeout, nil
	case reSignal.MatchString(out):
		// the test binary did not finish by itself
	case reTestsRan.MatchString(out):
		return outcomeFail, nil
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return "", fmt.Errorf("exited abnormally without a test result; end of its output:\n%s", strings.Join(lines, "\n"))
}
