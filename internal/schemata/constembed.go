package schemata

// Responsibilities of this file: deciding which mutants in constant
// expressions can be embedded.
//
// A constant expression cannot be a runtime branch, but where a constant is not
// required (a return value, a call argument, an initialiser, an operand of a
// non-constant operation) it can be replaced by
//
//	gokaijuConst[T](id, ORIGINAL, MUTATED)
//
// where T is the type the expression has in that place, written out, and
// ORIGINAL and MUTATED are the source text of the whole constant expression
// and of the same expression with one operator replaced. The compiler
// evaluates both as constants of type T, so rounding, untyped arithmetic and
// typed constants are exactly the real ones; at run time the helper picks one.
// A constant expression with several mutants nests one call per mutant (see
// embed.go).
//
// Everything that could make the replacement mean something else or fail to
// compile is decided here, before building: the context, the type and its
// spelling in the file, and (with go/types) that the expression and each
// mutated expression are valid constants of type T. When in doubt a mutant
// stays Fallback.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strconv"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

// constGroup is the outermost constant expression that contains a constant
// mutation site: it is replaced by a chain of gokaijuConst calls.
type constGroup struct {
	f          *file
	start, end int
	pos        token.Pos
	// t is the type of the expression in its place and typ its spelling in the
	// file; typ is empty when the expression cannot be embedded.
	t     types.Type
	typ   string
	units []*unit
}

// embedConst tries to embed the mutants of the constant unit u; nodes is the
// path from the file down to u's expression.
func (c *collector) embedConst(u *unit, nodes []ast.Node) {
	g := c.groupOf(nodes)
	if g == nil || g.typ == "" {
		return
	}
	u.group = g
	g.units = append(g.units, u)
	for _, m := range u.mutants {
		if c.convertsTo(g, mutatedText(g, u, m)) {
			m.Mode = mutant.Embedded
		}
	}
}

// mutatedText is the source of the group's expression with the operator of m
// replaced.
func mutatedText(g *constGroup, u *unit, m *mutant.Mutant) string {
	return string(replaceToken(g.f.src[g.start:g.end], u.opAt-g.start, m.Original, m.Replacement))
}

// groupOf finds, or creates, the group of the constant expression on top of
// nodes: the outermost expression above it that is still constant.
func (c *collector) groupOf(nodes []ast.Node) *constGroup {
	cur := len(nodes) - 1
	for cur > 0 {
		parent, ok := nodes[cur-1].(ast.Expr)
		if !ok {
			break
		}
		if _, paren := parent.(*ast.ParenExpr); !paren && c.pkg.info.Types[parent].Value == nil {
			break
		}
		cur--
	}
	o, ok := nodes[cur].(ast.Expr)
	if !ok || cur == 0 {
		return nil
	}
	if g, seen := c.groups[o]; seen {
		return g
	}
	g := &constGroup{
		f: c.f, pos: o.Pos(),
		start: c.off(o.Pos()), end: c.off(o.End()),
	}
	c.groups[o] = g
	g.typ = c.constType(g, o, nodes[:cur+1])
	return g
}

// constType returns the spelling of the type the constant expression o has in
// its place, or "" when it cannot be embedded. path ends with o.
func (c *collector) constType(g *constGroup, o ast.Expr, path []ast.Node) string {
	for _, b := range c.f.src[g.start:g.end] {
		if b == '\n' {
			return "" // the text is repeated: keep the line count
		}
	}
	if !c.treeOK(o) || !c.contextOK(o, path) {
		return ""
	}
	tv, ok := c.pkg.info.Types[o]
	if !ok || tv.Value == nil || tv.Type == nil {
		return ""
	}
	b, ok := tv.Type.Underlying().(*types.Basic)
	if !ok || b.Info()&types.IsUntyped != 0 || b.Info()&(types.IsInteger|types.IsFloat|types.IsBoolean) == 0 {
		return "" // untyped in its place, complex, string, type parameter ...
	}
	g.t = tv.Type
	g.typ = types.TypeString(tv.Type, c.qualifier)
	if !c.convertsTo(g, string(c.f.src[g.start:g.end])) {
		return ""
	}
	return g.typ
}

// qualifier spells packages the way this file imports them.
func (c *collector) qualifier(p *types.Package) string {
	if p == c.pkg.types {
		return ""
	}
	for _, imp := range c.f.ast.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != p.Path() {
			continue
		}
		if imp.Name == nil {
			return p.Name()
		}
		if imp.Name.Name == "." {
			return ""
		}
		return imp.Name.Name
	}
	return p.Path() // not importable by name here: convertsTo refuses it
}

// convertsTo reports whether "T(expr)", written where the group is, is a
// constant of exactly the group's type. That is the compiler's own check that
// expr fits T (overflow, truncation, division by zero) and that T can be
// spelled there.
func (c *collector) convertsTo(g *constGroup, expr string) bool {
	e, err := parser.ParseExprFrom(c.pkg.fset, "", g.typ+"("+expr+")", 0)
	if err != nil {
		return false
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	if err := types.CheckExpr(c.pkg.fset, c.pkg.types, g.pos, e, info); err != nil {
		return false
	}
	tv, ok := info.Types[e]
	return ok && tv.Value != nil && tv.Type != nil && types.Identical(tv.Type, g.t)
}

// treeOK accepts only constant expressions made of literals, constants,
// parentheses, unary + and -, the arithmetic and comparison operators and
// conversions. Shifts, iota, complex numbers, builtins and the like are left
// to the one-by-one builds.
func (c *collector) treeOK(e ast.Expr) bool {
	info := c.pkg.info
	switch e := e.(type) {
	case *ast.BasicLit:
		return e.Kind != token.IMAG
	case *ast.Ident:
		obj, ok := info.Uses[e].(*types.Const)
		return ok && obj != types.Universe.Lookup("iota")
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok {
			return false
		}
		if _, isPkg := info.Uses[x].(*types.PkgName); !isPkg {
			return false
		}
		_, isConst := info.Uses[e.Sel].(*types.Const)
		return isConst
	case *ast.ParenExpr:
		return c.treeOK(e.X)
	case *ast.UnaryExpr:
		return (e.Op == token.SUB || e.Op == token.ADD) && c.treeOK(e.X)
	case *ast.BinaryExpr:
		return embeddableOps[e.Op] && c.treeOK(e.X) && c.treeOK(e.Y)
	case *ast.CallExpr:
		return info.Types[e.Fun].IsType() && len(e.Args) == 1 && c.treeOK(e.Args[0])
	}
	return false
}

var embeddableOps = map[token.Token]bool{
	token.ADD: true, token.SUB: true, token.MUL: true, token.QUO: true, token.REM: true,
	token.LSS: true, token.LEQ: true, token.GTR: true, token.GEQ: true, token.EQL: true, token.NEQ: true,
}

// contextOK reports whether the constant expression o, the last node of path,
// may be replaced by a non-constant expression of its own type: it is a return
// value, a call argument, an initialiser, an assigned value, a composite
// literal element or an operand of a non-constant operation, and the type it
// converts to is not an interface (an untyped constant becomes its default type
// there, which is not worth reasoning about).
func (c *collector) contextOK(o ast.Expr, path []ast.Node) bool {
	if len(path) < 2 {
		return false
	}
	info := c.pkg.info
	parent := path[len(path)-2]
	switch p := parent.(type) {
	case *ast.ReturnStmt:
		i := indexOfExpr(p.Results, o)
		sig := c.enclosingSignature(path)
		return i >= 0 && sig != nil && sig.Results().Len() == len(p.Results) && notInterface(sig.Results().At(i).Type())
	case *ast.CallExpr:
		i := indexOfExpr(p.Args, o)
		return i >= 0 && c.argumentOK(p, i)
	case *ast.AssignStmt:
		i := indexOfExpr(p.Rhs, o)
		if i < 0 || len(p.Lhs) != len(p.Rhs) {
			return false
		}
		switch p.Tok {
		case token.DEFINE, token.ADD_ASSIGN, token.SUB_ASSIGN, token.MUL_ASSIGN, token.QUO_ASSIGN, token.REM_ASSIGN:
			return true
		case token.ASSIGN:
			tv, ok := info.Types[p.Lhs[i]]
			return ok && notInterface(tv.Type)
		}
		return false
	case *ast.ValueSpec:
		if len(path) < 3 {
			return false
		}
		decl, ok := path[len(path)-3].(*ast.GenDecl)
		i := indexOfExpr(p.Values, o)
		if !ok || decl.Tok != token.VAR || i < 0 || len(p.Values) != len(p.Names) {
			return false
		}
		if p.Type == nil {
			return true
		}
		tv, ok := info.Types[p.Type]
		return ok && notInterface(tv.Type)
	case *ast.CompositeLit:
		i := indexOfExpr(p.Elts, o)
		return i >= 0 && c.elementOK(p, i, nil, false)
	case *ast.KeyValueExpr:
		if len(path) < 3 {
			return false
		}
		lit, ok := path[len(path)-3].(*ast.CompositeLit)
		return ok && c.elementOK(lit, -1, p, ast.Expr(p.Key) == o)
	case *ast.BinaryExpr:
		if !embeddableOps[p.Op] {
			return false
		}
		if (p.Op == token.QUO || p.Op == token.REM) && p.Y == o {
			// A mutant that makes a constant divisor zero does not compile;
			// behind a run-time switch it would only panic.
			return false
		}
		other := p.X
		if other == o {
			other = p.Y
		}
		tv, ok := info.Types[other]
		return ok && tv.Type != nil && !isUntyped(tv.Type) && notInterface(tv.Type)
	}
	return false
}

// argumentOK checks the parameter that argument i of call is passed to.
func (c *collector) argumentOK(call *ast.CallExpr, i int) bool {
	info := c.pkg.info
	ftv, ok := info.Types[call.Fun]
	if !ok || ftv.IsType() || ftv.IsBuiltin() || ftv.Type == nil || call.Ellipsis.IsValid() {
		return false
	}
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	var name *ast.Ident
	switch f := fun.(type) {
	case *ast.Ident:
		name = f
	case *ast.SelectorExpr:
		name = f.Sel
	}
	if name != nil {
		if _, generic := info.Instances[name]; generic {
			return false // inference may depend on the argument being untyped
		}
	}
	sig, ok := ftv.Type.Underlying().(*types.Signature)
	if !ok {
		return false
	}
	params := sig.Params()
	n := params.Len()
	switch {
	case sig.Variadic() && i >= n-1:
		slice, ok := params.At(n - 1).Type().(*types.Slice)
		return ok && notInterface(slice.Elem())
	case i < n:
		return notInterface(params.At(i).Type())
	}
	return false
}

// elementOK checks the element type a composite literal element converts to:
// element i of lit when kv is nil, else the key or the value of kv.
func (c *collector) elementOK(lit *ast.CompositeLit, i int, kv *ast.KeyValueExpr, isKey bool) bool {
	tv, ok := c.pkg.info.Types[lit]
	if !ok || tv.Type == nil {
		return false
	}
	var elem types.Type
	switch u := tv.Type.Underlying().(type) {
	case *types.Slice:
		if isKey {
			return false // an index must be constant
		}
		elem = u.Elem()
	case *types.Array:
		if isKey {
			return false
		}
		elem = u.Elem()
	case *types.Map:
		if kv == nil {
			return false
		}
		elem = u.Elem()
		if isKey {
			elem = u.Key()
		}
	case *types.Struct:
		if isKey {
			return false
		}
		if kv == nil {
			if i >= u.NumFields() {
				return false
			}
			elem = u.Field(i).Type()
			break
		}
		name, ok := kv.Key.(*ast.Ident)
		if !ok {
			return false
		}
		for f := range u.NumFields() {
			if u.Field(f).Name() == name.Name {
				elem = u.Field(f).Type()
			}
		}
	}
	return elem != nil && notInterface(elem)
}

// enclosingSignature is the signature of the innermost function around the end
// of path.
func (c *collector) enclosingSignature(path []ast.Node) *types.Signature {
	for i := len(path) - 1; i >= 0; i-- {
		switch n := path[i].(type) {
		case *ast.FuncLit:
			sig, _ := c.pkg.info.Types[n].Type.(*types.Signature)
			return sig
		case *ast.FuncDecl:
			if fn, ok := c.pkg.info.Defs[n.Name].(*types.Func); ok {
				sig, _ := fn.Type().(*types.Signature)
				return sig
			}
			return nil
		}
	}
	return nil
}

func indexOfExpr(list []ast.Expr, e ast.Expr) int {
	for i, x := range list {
		if x == e {
			return i
		}
	}
	return -1
}

// notInterface is false for interfaces and for type parameters, whose
// underlying type is their constraint interface.
func notInterface(t types.Type) bool { return t != nil && !types.IsInterface(t) }

func isUntyped(t types.Type) bool {
	b, ok := t.(*types.Basic)
	return ok && b.Info()&types.IsUntyped != 0
}
