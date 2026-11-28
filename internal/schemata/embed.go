package schemata

// Responsibilities of this file: turning a Plan into source overlays.
//
//   - Schemata embeds every Embedded mutant as a call to a generic helper
//     (see helper.go) so that one test binary holds all of them. Operands are
//     passed through unchanged, which keeps their evaluation count and order,
//     and the operator token is replaced by "," in place so that no line is
//     added or removed.
//   - Single applies one mutant by replacing its operator token.
//   - Locate maps a compile-error position in a Schemata output back to the
//     mutants that were embedded there.

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// helperPath is the path of the generated helper file. Its name sorts before
// every Go file the compiler gets for the package, which is what keeps the
// program's initialisation order. Two things are needed together: the helper's
// variables have no initialisers (see helper.go), and they are declared before
// everything else. A package variable whose initialiser reaches the helper
// depends on the helper's variables, and the compiler delays such a variable
// behind unrelated ones when the helper's variables are declared later, even
// if they have no initialiser.
//
// The go tool passes files to the compiler in name order and only considers
// the package's Go files (not names starting with "." or "_", directories,
// files excluded by build constraints), which is what Package.goFiles holds.
// The name is "0…0_gokaiju_schemata.go" with enough zeros to sort before each
// of them. That is impossible when a file's name continues, after its leading
// zeros, with a byte below '0' (such as "0.go" or "00-x.go"); that is an error
// naming the file.
func (p *Plan) helperPath() (string, error) {
	zeros := 1
	for _, name := range p.Pkg.goFiles {
		lead := 0
		for lead < len(name) && name[lead] == '0' {
			lead++
		}
		if lead == len(name) || name[lead] < '0' {
			return "", fmt.Errorf("cannot place the helper file before %s: its name sorts before every name of the form 0…0_gokaiju_schemata.go", name)
		}
		zeros = max(zeros, lead+1)
	}
	return filepath.Join(p.Pkg.Dir, strings.Repeat("0", zeros)+"_gokaiju_schemata.go"), nil
}

// outRange is the span a unit occupies in a Schemata output, as 1-based
// line/column positions; the end is exclusive.
type outRange struct {
	file         string
	sl, sc       int
	el, ec       int
	start, end   int // byte offsets, for ordering
	embeddedHere []*mutant.Mutant
}

// item is a piece of an output being built: an embedded unit, a constant
// expression written as a chain of gokaijuConst calls, or a zero-length
// insertion (a reach probe).
type item struct {
	start, end int
	u          *unit
	g          *constGroup
	cms        []constMutant // the embedded mutants of g, in ID order
	ins        string
}

func (it item) insertion() bool { return it.u == nil && it.g == nil }

// constMutant is a mutant of a constant expression with its unit.
type constMutant struct {
	u *unit
	m *mutant.Mutant
}

// Schemata returns an overlay (absolute file path to content) with every mutant
// whose Mode is Embedded compiled in, plus the helper file
// <Dir>/0_gokaiju_schemata.go (see helperPath for the name). Each statement that contains a Fallback mutant
// gets a reach probe right before it, and the Probe field of those mutants is
// set (renumbered on every call). The ranges of the embedded mutants are
// remembered for Locate. For a module whose language version is below go1.21
// the output must be compiled with the flags of CompilerFlags.
func (p *Plan) Schemata() (map[string][]byte, error) {
	probes := p.assignProbes()

	embedded := make(map[*unit]bool)
	groups := make(map[*constGroup][]constMutant)
	for _, m := range p.Mutants {
		if m.Mode != mutant.Embedded {
			continue
		}
		u := p.units[m]
		if u.group != nil {
			groups[u.group] = append(groups[u.group], constMutant{u, m})
		} else {
			embedded[u] = true
		}
	}

	overlay := make(map[string][]byte)
	p.ranges = nil
	for _, f := range p.Pkg.files {
		var items []item
		for u := range embedded {
			if u.f == f {
				items = append(items, item{start: u.start, end: u.end, u: u})
			}
		}
		for g, cms := range groups {
			if g.f == f {
				items = append(items, item{start: g.start, end: g.end, g: g, cms: cms})
			}
		}
		for a, n := range probes {
			if a.f == f {
				items = append(items, item{start: a.start, end: a.start, ins: "gokaijuProbe(" + strconv.Itoa(n) + "); "})
			}
		}
		if len(items) == 0 {
			continue
		}
		// Outer items first; at one offset a zero-length insertion comes before
		// a unit that starts there, because it belongs before the whole unit.
		sort.Slice(items, func(i, j int) bool {
			a, b := items[i], items[j]
			if a.start != b.start {
				return a.start < b.start
			}
			if a.insertion() != b.insertion() {
				return a.insertion()
			}
			return a.end > b.end
		})
		e := &emitter{f: f, items: items}
		e.emitRange(0, len(f.src))
		overlay[f.path] = e.out
		p.recordRanges(e)
	}

	p.marks = false
	if tests, ok := p.markTests(); ok {
		p.marks = true
		for path, src := range tests {
			overlay[path] = src
		}
	}

	helper, err := p.helperPath()
	if err != nil {
		return nil, err
	}
	overlay[helper] = helperSource(p.Pkg.name, len(p.Mutants), len(probes))
	return overlay, nil
}

// assignProbes numbers the statements that contain a Fallback mutant and sets
// Mutant.Probe accordingly. Mutants outside any statement list keep Probe 0.
func (p *Plan) assignProbes() map[*anchor]int {
	probes := make(map[*anchor]int)
	for _, m := range p.Mutants {
		m.Probe = 0
		if m.Mode != mutant.Fallback {
			continue
		}
		a := p.units[m].anchor
		if a == nil {
			continue
		}
		n, ok := probes[a]
		if !ok {
			n = len(probes) + 1
			probes[a] = n
		}
		m.Probe = n
	}
	return probes
}

type emitter struct {
	f     *file
	items []item
	i     int
	out   []byte
	spans []span
}

type span struct {
	ms         []*mutant.Mutant // the embedded mutants in this span
	start, end int              // offsets in out
}

// embeddedOf returns the mutants of u that are still embedded.
func (e *emitter) embeddedOf(u *unit) []*mutant.Mutant {
	var out []*mutant.Mutant
	for _, m := range u.mutants {
		if m.Mode == mutant.Embedded {
			out = append(out, m)
		}
	}
	return out
}

// group writes a constant expression as a chain of gokaijuConst calls, one per
// embedded mutant: the innermost call chooses between the original expression
// and the first mutant's, the next wraps it for the second, and so on. The
// text is repeated as written, on one line (constType checked that).
func (e *emitter) group(it item) {
	g := it.g
	start := len(e.out)
	for i := len(it.cms) - 1; i >= 0; i-- {
		e.write("gokaijuConst[" + g.typ + "](" + strconv.Itoa(it.cms[i].m.ID) + ", ")
	}
	e.out = append(e.out, g.f.src[g.start:g.end]...)
	var ms []*mutant.Mutant
	for _, cm := range it.cms {
		e.write(", " + mutatedText(g, cm.u, cm.m) + ")")
		ms = append(ms, cm.m)
	}
	e.spans = append(e.spans, span{ms: ms, start: start, end: len(e.out)})
}

// emitRange writes src[lo:hi] with the items starting inside it applied.
func (e *emitter) emitRange(lo, hi int) {
	src := e.f.src
	pos := lo
	for e.i < len(e.items) && e.items[e.i].start < hi {
		it := e.items[e.i]
		e.i++
		e.out = append(e.out, src[pos:it.start]...)
		switch {
		case it.g != nil:
			e.group(it)
			pos = it.end
		case it.u != nil:
			e.unit(it.u)
			pos = it.u.end
		default:
			e.out = append(e.out, it.ins...)
			pos = it.end
		}
	}
	e.out = append(e.out, src[pos:hi]...)
}

func (e *emitter) write(s string) { e.out = append(e.out, s...) }

func (e *emitter) unit(u *unit) {
	src := e.f.src
	start := len(e.out)
	switch u.kind {
	case kindArith:
		e.write(arithHelper[u.op] + "(")
		e.operands(u, ",")
		e.write(", " + strconv.Itoa(u.mutants[0].ID) + ")")
	case kindOrdered:
		e.write("(" + orderedHelper[u.op] + "(")
		e.operands(u, ",")
		e.write(", " + strconv.Itoa(e.idOf(u.mutants[0])) + ", " + strconv.Itoa(e.idOf(u.mutants[1])) + ") == gokaijuTrue)")
	case kindEqual:
		e.write("((")
		e.operands(u, u.op)
		e.write(") != gokaijuOn(" + strconv.Itoa(u.mutants[0].ID) + "))")
	case kindIncDec:
		e.write(incdecHelper[u.op] + "(&")
		e.emitRange(u.x0, u.x1)
		e.out = append(e.out, src[u.x1:u.opAt]...)
		e.write(", " + strconv.Itoa(u.mutants[0].ID) + ")")
	case kindNeg:
		e.write("gokaijuNeg(")
		e.out = append(e.out, src[u.opAt+1:u.x0]...)
		e.emitRange(u.x0, u.x1)
		e.write(", " + strconv.Itoa(u.mutants[0].ID) + ")")
	}
	e.spans = append(e.spans, span{ms: e.embeddedOf(u), start: start, end: len(e.out)})
}

// idOf is the ID passed to the helper for m: 0 when m is no longer embedded.
func (e *emitter) idOf(m *mutant.Mutant) int {
	if m.Mode != mutant.Embedded {
		return 0
	}
	return m.ID
}

// operands writes "X<sep>Y" for a binary unit, keeping the text around the
// operator token (comments, line breaks) and replacing the token by sep.
func (e *emitter) operands(u *unit, sep string) {
	src := e.f.src
	e.emitRange(u.x0, u.x1)
	e.out = append(e.out, src[u.x1:u.opAt]...)
	e.write(sep)
	e.out = append(e.out, src[u.opAt+len(u.op):u.y0]...)
	e.emitRange(u.y0, u.y1)
}

var arithHelper = map[string]string{
	"+": "gokaijuAddSub", "-": "gokaijuSubAdd", "*": "gokaijuMulDiv", "/": "gokaijuDivMul", "%": "gokaijuRemMul",
}

var orderedHelper = map[string]string{
	"<": "gokaijuLt", "<=": "gokaijuLe", ">": "gokaijuGt", ">=": "gokaijuGe",
}

var incdecHelper = map[string]string{"++": "gokaijuInc", "--": "gokaijuDec"}

// recordRanges converts the spans of e into line/column ranges.
func (p *Plan) recordRanges(e *emitter) {
	var lineStarts []int
	lineStarts = append(lineStarts, 0)
	for i, c := range e.out {
		if c == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	pos := func(off int) (line, col int) {
		l := sort.Search(len(lineStarts), func(i int) bool { return lineStarts[i] > off }) - 1
		return l + 1, off - lineStarts[l] + 1
	}
	for _, s := range e.spans {
		r := outRange{file: e.f.path, start: s.start, end: s.end}
		r.sl, r.sc = pos(s.start)
		r.el, r.ec = pos(s.end)
		r.embeddedHere = s.ms
		p.ranges = append(p.ranges, r)
	}
}

// Locate returns the Embedded mutants whose embedded form in the output of the
// last Schemata call contains the 1-based position, innermost first. It returns
// nil when no mutant does.
func (p *Plan) Locate(file string, line, col int) []*mutant.Mutant {
	file = filepath.Clean(file)
	var hit []outRange
	for _, r := range p.ranges {
		if r.file != file {
			continue
		}
		if (line > r.sl || line == r.sl && col >= r.sc) && (line < r.el || line == r.el && col < r.ec) {
			hit = append(hit, r)
		}
	}
	// Nested ranges share their outer range's end or lie inside it, so the
	// latest start is the innermost; equal starts are ordered by the earlier end.
	sort.Slice(hit, func(i, j int) bool {
		if hit[i].start != hit[j].start {
			return hit[i].start > hit[j].start
		}
		return hit[i].end < hit[j].end
	})
	var out []*mutant.Mutant
	for _, r := range hit {
		out = append(out, r.embeddedHere...)
	}
	return out
}

// Single returns an overlay with only m applied, by replacing its operator
// token. It has no helper file and needs no environment variable.
func (p *Plan) Single(m *mutant.Mutant) (map[string][]byte, error) {
	u, ok := p.units[m]
	if !ok {
		return nil, fmt.Errorf("mutant %d does not belong to this plan", m.ID)
	}
	return map[string][]byte{u.f.path: replaceToken(u.f.src, u.opAt, m.Original, m.Replacement)}, nil
}

// replaceToken returns src with the operator token orig at offset at replaced
// by repl. A "+" or "-" is kept from fusing with a neighbour into "++" or "--".
func replaceToken(src []byte, at int, orig, repl string) []byte {
	end := at + len(orig)
	if (repl == "+" || repl == "-") && at > 0 && src[at-1] == repl[0] {
		repl = " " + repl
	}
	if (repl == "+" || repl == "-") && end < len(src) && src[end] == repl[len(repl)-1] {
		repl += " "
	}
	out := make([]byte, 0, len(src)+2)
	out = append(out, src[:at]...)
	out = append(out, repl...)
	return append(out, src[end:]...)
}
