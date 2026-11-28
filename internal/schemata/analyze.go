package schemata

// Responsibilities of this file: finding every mutation site of a package
// (gremlins' five operators), numbering the mutants and deciding how each one
// can be executed: Embedded behind a runtime switch, Fallback as a build of its
// own, or Rejected because it can never compile.

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// Plan is the analysed package. Mutants are in ID order. The caller may change
// Mutant.Mode (Embedded to Fallback) after a build failure and ask for the
// overlays again.
type Plan struct {
	Pkg     *Package
	Mutants []*mutant.Mutant

	units  map[*mutant.Mutant]*unit
	ranges []outRange // set by the last Schemata call, used by Locate
	marks  bool       // set by the last Schemata call: see MarksTests
}

type unitKind int

const (
	kindArith unitKind = iota
	kindOrdered
	kindEqual
	kindIncDec
	kindNeg
)

// unit is one operator token with the source ranges of its operands. A
// relational operator such as < has two mutants (boundary and negation) that
// share one unit, so that they share one embedded call.
type unit struct {
	f          *file
	kind       unitKind
	op         string
	start, end int // the whole expression or statement
	opAt       int // offset of the operator token
	x0, x1     int // first operand
	y0, y1     int // second operand (binary operators only)
	mutants    []*mutant.Mutant
	anchor     *anchor // statement that gets the reach probe; nil outside functions
	// group is set for a constant unit whose mutants may be embedded: the
	// constant expression that is switched as a whole (see constembed.go).
	group *constGroup
}

// anchor is a statement in a statement list: a reach probe placed right before
// it is reached exactly when the statement is.
type anchor struct {
	f     *file
	start int // offset of the statement
}

var arithReplacement = map[token.Token]string{
	token.ADD: "-", token.SUB: "+", token.MUL: "/", token.QUO: "*", token.REM: "*",
}

var boundaryReplacement = map[token.Token]string{
	token.LSS: "<=", token.LEQ: "<", token.GTR: ">=", token.GEQ: ">",
}

var negationReplacement = map[token.Token]string{
	token.EQL: "!=", token.NEQ: "==",
	token.LSS: ">=", token.LEQ: ">", token.GTR: "<=", token.GEQ: "<",
}

// Analyze finds the mutants of pkg and classifies them.
func Analyze(pkg *Package) (*Plan, error) {
	type found struct {
		m *mutant.Mutant
		u *unit
	}
	var all []found
	for _, f := range pkg.files {
		c := &collector{pkg: pkg, f: f}
		c.run()
		for _, u := range c.units {
			for _, m := range u.mutants {
				all = append(all, found{m, u})
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.u.f != b.u.f {
			return a.u.f.path < b.u.f.path
		}
		if a.u.opAt != b.u.opAt {
			return a.u.opAt < b.u.opAt
		}
		return a.m.Type < b.m.Type
	})
	p := &Plan{Pkg: pkg, units: make(map[*mutant.Mutant]*unit, len(all))}
	for i, fm := range all {
		fm.m.ID = i + 1
		p.Mutants = append(p.Mutants, fm.m)
		p.units[fm.m] = fm.u
	}
	return p, nil
}

// Keep drops the mutants keep does not hold for. The plan then embeds, builds
// and lists only the others, renumbered from 1 in the same order. A dropped
// mutant gets the Mode Excluded and no longer belongs to the plan. Keep must be
// called before Schemata.
func (p *Plan) Keep(keep func(*mutant.Mutant) bool) {
	kept := make([]*mutant.Mutant, 0, len(p.Mutants))
	for _, m := range p.Mutants {
		if !keep(m) {
			// The unit still lists m next to the mutants that share its
			// operator; the mode is what keeps it out of their embedded call.
			m.Mode = mutant.Excluded
			delete(p.units, m)
			continue
		}
		kept = append(kept, m)
	}
	for i, m := range kept {
		m.ID = i + 1
	}
	p.Mutants = kept
}

type collector struct {
	pkg     *Package
	f       *file
	units   []*unit
	anchors map[ast.Node]*anchor
	groups  map[ast.Expr]*constGroup
}

func (c *collector) run() {
	c.anchors = make(map[ast.Node]*anchor)
	c.groups = make(map[ast.Expr]*constGroup)
	var nodes []ast.Node
	ast.Inspect(c.f.ast, func(n ast.Node) bool {
		if n == nil {
			nodes = nodes[:len(nodes)-1]
			return true
		}
		nodes = append(nodes, n)
		switch n := n.(type) {
		case *ast.BinaryExpr:
			c.binary(n, c.anchorOf(nodes), nodes)
		case *ast.UnaryExpr:
			if n.Op == token.SUB {
				c.neg(n, c.anchorOf(nodes), nodes)
			}
		case *ast.IncDecStmt:
			c.incdec(n, c.anchorOf(nodes))
		}
		return true
	})
}

// anchorOf returns the probe site for the node on top of the stack: the
// innermost enclosing statement that sits directly in a statement list (a
// block, a case clause or a select clause body), refined in three cases.
//
//   - The condition of an "else if" without an init statement is its own site:
//     the probe goes into the init position ("else if gokaijuProbe(n); cond"),
//     so it is reached only when the earlier conditions of the chain failed. An
//     "else if" with an init statement stays with the first "if" of its chain.
//   - A labeled statement gets its probe after the label ("L: probe; stmt"),
//     so that a goto to L passes it.
//   - When the labeled statement is a for, range, switch, type switch or select,
//     the label must stay on it (break and continue name it), so what is fixed
//     to that statement (header, case expressions) has no probe (nil, "always
//     reached"). Statements in its body keep their own probes.
//
// It is nil when no site exists (package-level declarations, function
// signatures).
func (c *collector) anchorOf(nodes []ast.Node) *anchor {
	for i := len(nodes) - 1; i > 0; i-- {
		n := nodes[i]
		if ifs, ok := n.(*ast.IfStmt); ok && ifs.Init == nil && i+1 < len(nodes) && nodes[i+1] == ast.Node(ifs.Cond) {
			if outer, ok := nodes[i-1].(*ast.IfStmt); ok && ast.Node(outer.Else) == n {
				return c.anchorAt(ifs.Cond)
			}
		}
		if !inStatementList(n, nodes[i-1]) {
			continue
		}
		inner := n
		for {
			labeled, ok := inner.(*ast.LabeledStmt)
			if !ok {
				break
			}
			inner = labeled.Stmt
		}
		if inner != n {
			switch inner.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
				return nil
			}
		}
		return c.anchorAt(inner)
	}
	return nil
}

// anchorAt returns the probe site right before node, one per node.
func (c *collector) anchorAt(node ast.Node) *anchor {
	a, ok := c.anchors[node]
	if !ok {
		a = &anchor{f: c.f, start: c.off(node.Pos())}
		c.anchors[node] = a
	}
	return a
}

// inStatementList reports whether n is an element of a statement list of
// parent. Case and select clauses are statements in go/ast but only ever sit
// in a switch or select body, where nothing may be inserted between them.
func inStatementList(n, parent ast.Node) bool {
	switch n.(type) {
	case *ast.CaseClause, *ast.CommClause:
		return false
	}
	if _, ok := n.(ast.Stmt); !ok {
		return false
	}
	switch p := parent.(type) {
	case *ast.BlockStmt, *ast.CaseClause:
		return true
	case *ast.CommClause:
		return n != ast.Node(p.Comm)
	}
	return false
}

func (c *collector) off(pos token.Pos) int {
	return c.pkg.fset.PositionFor(pos, false).Offset
}

func (c *collector) add(u *unit, opPos token.Pos, typ mutant.Type, orig, repl string, mode mutant.Mode) {
	p := c.pkg.fset.PositionFor(opPos, false)
	m := &mutant.Mutant{
		File: c.f.path, Line: p.Line, Column: p.Column,
		Type: typ, Original: orig, Replacement: repl, Mode: mode,
	}
	if mode == mutant.Rejected {
		m.Status = mutant.NotViable
	}
	u.mutants = append(u.mutants, m)
}

func (c *collector) newUnit(kind unitKind, op string, start, end token.Pos, opPos token.Pos, a *anchor) *unit {
	u := &unit{
		f: c.f, kind: kind, op: op,
		start: c.off(start), end: c.off(end), opAt: c.off(opPos), anchor: a,
	}
	c.units = append(c.units, u)
	return u
}

func (c *collector) binary(e *ast.BinaryExpr, a *anchor, nodes []ast.Node) {
	var kind unitKind
	switch e.Op {
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM:
		kind = kindArith
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		kind = kindOrdered
	case token.EQL, token.NEQ:
		kind = kindEqual
	default:
		return
	}
	mode := mutant.Embedded
	tv, ok := c.pkg.info.Types[e]
	switch {
	case ok && kind == kindArith && e.Op == token.ADD && isString(tv.Type):
		mode = mutant.Rejected // "a - b" on strings never compiles, constant or not
	case !ok || tv.Value != nil:
		mode = mutant.Fallback // constant expression: cannot be a runtime branch
	case kind == kindArith && e.Op == token.MUL && isConstZero(c.pkg.info.Types[e.Y]):
		mode = mutant.Fallback // "x / 0" must be seen by the compiler
	}
	u := c.newUnit(kind, e.Op.String(), e.Pos(), e.End(), e.OpPos, a)
	u.x0, u.x1 = c.off(e.X.Pos()), c.off(e.X.End())
	u.y0, u.y1 = c.off(e.Y.Pos()), c.off(e.Y.End())
	switch kind {
	case kindArith:
		c.add(u, e.OpPos, mutant.ArithmeticBase, e.Op.String(), arithReplacement[e.Op], mode)
	case kindOrdered:
		c.add(u, e.OpPos, mutant.ConditionalsBoundary, e.Op.String(), boundaryReplacement[e.Op], mode)
		c.add(u, e.OpPos, mutant.ConditionalsNegation, e.Op.String(), negationReplacement[e.Op], mode)
	case kindEqual:
		c.add(u, e.OpPos, mutant.ConditionalsNegation, e.Op.String(), negationReplacement[e.Op], mode)
	}
	if ok && tv.Value != nil && mode == mutant.Fallback {
		c.embedConst(u, nodes)
	}
}

func (c *collector) neg(e *ast.UnaryExpr, a *anchor, nodes []ast.Node) {
	mode := mutant.Embedded
	tv, ok := c.pkg.info.Types[e]
	isConst := ok && tv.Value != nil
	if !ok || isConst {
		mode = mutant.Fallback
	}
	u := c.newUnit(kindNeg, "-", e.Pos(), e.End(), e.OpPos, a)
	u.x0, u.x1 = c.off(e.X.Pos()), c.off(e.X.End())
	c.add(u, e.OpPos, mutant.InvertNegatives, "-", "+", mode)
	if isConst {
		c.embedConst(u, nodes)
	}
}

func (c *collector) incdec(s *ast.IncDecStmt, a *anchor) {
	mode := mutant.Embedded
	if isMapIndex(c.pkg.info, s.X) {
		mode = mutant.Fallback // map elements are not addressable
	}
	orig, repl := "++", "--"
	if s.Tok == token.DEC {
		orig, repl = "--", "++"
	}
	u := c.newUnit(kindIncDec, orig, s.Pos(), s.End(), s.TokPos, a)
	u.x0, u.x1 = c.off(s.X.Pos()), c.off(s.X.End())
	c.add(u, s.TokPos, mutant.IncrementDecrement, orig, repl, mode)
}

func isString(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

func isConstZero(tv types.TypeAndValue) bool {
	v := tv.Value
	if v == nil {
		return false
	}
	switch v.Kind() {
	case constant.Int, constant.Float, constant.Complex:
		return constant.Sign(v) == 0
	}
	return false
}

func isMapIndex(info *types.Info, e ast.Expr) bool {
	ix, ok := ast.Unparen(e).(*ast.IndexExpr)
	if !ok {
		return false
	}
	tv, ok := info.Types[ix.X]
	if !ok || tv.Type == nil {
		return false
	}
	_, isMap := tv.Type.Underlying().(*types.Map)
	return isMap
}
