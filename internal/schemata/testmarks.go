package schemata

// Responsibilities of this file: marking the top-level test functions of a
// package so that the instrumented binary records which mutation sites each test
// reaches (see the test lines of mutant.EnvCover).
//
// A mark is the statement gokaijuTest("TestXxx"); put right after the "{" of
// the function, on the same line, in the package's in-package test files. It is
// done only when the runner can rely on it: every top-level test must get a
// mark, tests must run one after the other, and nothing may run tests from a
// place the marks do not cover. When that cannot be decided the package is not
// marked (Plan.MarksTests is false) and the test files are left alone.

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MarksTests reports whether the last Schemata call put a mark at the start of
// every top-level test function of the package. If it did, the instrumented
// binary writes a test line when each of them starts, and the overlay contains
// the package's test files. It is false when the packages's tests cannot all be
// marked: external test packages, Example and Fuzz functions, t.Parallel,
// a TestMain that does not call m.Run exactly once, cgo test files, tests that
// are referred to by other code, or anything else this file could not decide.
func (p *Plan) MarksTests() bool { return p.marks }

type listedTests struct {
	ImportPath                string
	TestGoFiles, XTestGoFiles []string
}

// listTestFiles asks go list which test files the packages matching patterns
// have, by import path. It returns nil when go list fails; the packages then
// have no marks.
func listTestFiles(dir string, patterns []string) map[string]listedTests {
	args := append([]string{"list", "-e", "-json=ImportPath,TestGoFiles,XTestGoFiles"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	listed := map[string]listedTests{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var t listedTests
		if err := dec.Decode(&t); err != nil {
			return nil
		}
		listed[t.ImportPath] = t
	}
	return listed
}

// markTests returns the package's test files with the marks put in, or false
// when the package cannot be marked.
func (p *Plan) markTests() (map[string][]byte, bool) {
	pkg := p.Pkg
	if !pkg.testsKnown || len(pkg.xtestGoFiles) > 0 || len(pkg.testGoFiles) == 0 {
		return nil, false
	}
	fset := token.NewFileSet()
	type testFile struct {
		path string
		src  []byte
		ast  *ast.File
	}
	var files []testFile
	for _, name := range pkg.testGoFiles {
		path := filepath.Join(pkg.Dir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, false
		}
		af, err := parser.ParseFile(fset, path, src, 0)
		if err != nil || af.Name.Name != pkg.name {
			return nil, false
		}
		files = append(files, testFile{path, src, af})
	}

	type mark struct {
		offset int
		name   string
	}
	marks := map[string][]mark{} // by file path
	tests := map[string]bool{}
	mains := 0
	var testMain *ast.FuncDecl
	declNames := map[*ast.Ident]bool{}
	for _, f := range files {
		testing, ok := importName(f.ast, "testing")
		if !ok {
			return nil, false
		}
		for _, imp := range f.ast.Imports {
			if imp.Path.Value == `"C"` {
				return nil, false
			}
		}
		for _, d := range f.ast.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			name := fn.Name.Name
			declNames[fn.Name] = true
			switch {
			case isTestName(name, "Example"), isTestName(name, "Fuzz"):
				return nil, false
			case name == "TestMain":
				if !hasTestingSignature(fn, testing, "M") {
					return nil, false
				}
				mains++
				testMain = fn
			case isTestName(name, "Test"):
				if !hasTestingSignature(fn, testing, "T") || fn.Body == nil {
					return nil, false
				}
				tests[name] = true
				marks[f.path] = append(marks[f.path], mark{fset.Position(fn.Body.Lbrace).Offset + 1, name})
			}
		}
	}
	if len(tests) == 0 || mains > 1 {
		return nil, false
	}
	if testMain != nil && !runsOnce(testMain) {
		return nil, false
	}

	// Parallel tests overlap, and a test function that is called or passed on
	// would switch sections in the middle of another test.
	for _, f := range files {
		ok := true
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if n.Sel.Name == "Parallel" {
					ok = false
				}
			case *ast.Ident:
				if tests[n.Name] && !declNames[n] {
					ok = false
				}
			}
			return ok
		})
		if !ok {
			return nil, false
		}
	}

	overlay := map[string][]byte{}
	for _, f := range files {
		ms := marks[f.path]
		if len(ms) == 0 {
			continue
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i].offset < ms[j].offset })
		out := make([]byte, 0, len(f.src)+len(ms)*32)
		pos := 0
		for _, m := range ms {
			out = append(out, f.src[pos:m.offset]...)
			out = append(out, "gokaijuTest("+strconv.Quote(m.name)+"); "...)
			pos = m.offset
		}
		overlay[f.path] = append(out, f.src[pos:]...)
	}
	return overlay, true
}

// importName returns the name the file gives the package with the path: false
// when it is not imported, or imported as "." or "_".
func importName(f *ast.File, path string) (string, bool) {
	for _, imp := range f.Imports {
		if imp.Path.Value != strconv.Quote(path) {
			continue
		}
		if imp.Name == nil {
			return path, true
		}
		if imp.Name.Name == "." || imp.Name.Name == "_" {
			return "", false
		}
		return imp.Name.Name, true
	}
	return "", false
}

// isTestName is go test's rule for the names of tests, examples and fuzz
// targets: the prefix, then nothing or something that does not start in lower
// case.
func isTestName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	if len(name) == len(prefix) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len(prefix):])
	return !unicode.IsLower(r)
}

// hasTestingSignature reports whether fn is func(x *testing.<typ>) with no
// results and no type parameters.
func hasTestingSignature(fn *ast.FuncDecl, testing, typ string) bool {
	t := fn.Type
	if t.TypeParams != nil || (t.Results != nil && len(t.Results.List) > 0) || t.Params == nil || len(t.Params.List) != 1 {
		return false
	}
	field := t.Params.List[0]
	if len(field.Names) > 1 {
		return false
	}
	star, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != typ {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == testing
}

// runsOnce reports whether TestMain calls m.Run exactly once, outside any loop
// or function literal, and uses m for nothing else.
func runsOnce(fn *ast.FuncDecl) bool {
	field := fn.Type.Params.List[0]
	if len(field.Names) != 1 || fn.Body == nil {
		return false
	}
	m := field.Names[0].Name
	runs, uses, ok := 0, 0, true
	var stack []ast.Node
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == m {
				uses++
			}
		case *ast.CallExpr:
			sel, isSel := n.Fun.(*ast.SelectorExpr)
			if !isSel || sel.Sel.Name != "Run" {
				break
			}
			if id, isIdent := sel.X.(*ast.Ident); !isIdent || id.Name != m {
				break
			}
			runs++
			for _, s := range stack {
				switch s.(type) {
				case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit, *ast.GoStmt, *ast.DeferStmt:
					ok = false
				}
			}
		}
		return true
	})
	return ok && runs == 1 && uses == 1
}
