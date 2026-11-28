// Package schemata reads a Go package, finds every mutation site and produces
// the source overlays gokaiju builds: one with all embeddable mutants compiled
// in behind a runtime switch (a "mutant schemata"), and one with a single
// mutant applied by plain operator replacement.
//
// Responsibilities of this file: loading packages with syntax and type
// information (test files excluded) and holding the per-file data the other
// files of the package work on. Source files are never modified on disk.
package schemata

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"go/version"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Package is one loaded package: its non-test syntax and type information.
type Package struct {
	ImportPath string
	// Dir is the absolute, symlink-resolved directory of the package.
	Dir string
	// Module is the module path and ModuleDir the absolute directory of its
	// go.mod.
	Module    string
	ModuleDir string

	name  string
	fset  *token.FileSet
	info  *types.Info
	types *types.Package
	files []*file // sorted by path
	// goFiles are the base names of the package's non-test Go files as the go
	// tool lists them: the files the compiler gets, in name order.
	goFiles []string
	// oldLang is true when the module's language version is below go1.21.
	// The embedded calls need generics with untyped-constant inference, so
	// such a package must be compiled with -lang=go1.21 (see CompilerFlags).
	oldLang bool
	// testsKnown says that go list reported the test files below. They are
	// base names in the package directory: the in-package test files and the
	// external (package p_test) ones.
	testsKnown                bool
	testGoFiles, xtestGoFiles []string
}

// file is one analysable source file.
type file struct {
	// path is the absolute path of the file as the go tool opens it: the
	// symlink-resolved package directory joined with the file's own name (a
	// source file that is itself a symlink keeps its name). It is the key used
	// in overlays.
	path string
	src  []byte
	ast  *ast.File
}

// Load reads the packages matched by patterns, resolved from dir. Only the
// non-test Go files are kept, and files importing "C" are not analysed. A
// package that does not type-check is an error.
func Load(dir string, patterns []string) ([]*Package, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedImports | packages.NeedTypes | packages.NeedTypesInfo |
			packages.NeedSyntax | packages.NeedModule,
		Dir:   absDir,
		Tests: false,
	}
	loaded, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load packages: %w", err)
	}
	tests := listTestFiles(absDir, patterns)
	var out []*Package
	for _, lp := range loaded {
		if len(lp.Errors) > 0 {
			msgs := make([]string, len(lp.Errors))
			for i, e := range lp.Errors {
				msgs[i] = e.Error()
			}
			return nil, fmt.Errorf("package %s: %s", lp.PkgPath, strings.Join(msgs, "; "))
		}
		if lp.Module == nil {
			return nil, fmt.Errorf("package %s is not part of a module", lp.PkgPath)
		}
		p, err := newPackage(lp)
		if err != nil {
			return nil, err
		}
		if t, ok := tests[lp.PkgPath]; ok {
			p.testsKnown = true
			p.testGoFiles, p.xtestGoFiles = t.TestGoFiles, t.XTestGoFiles
		}
		out = append(out, p)
	}
	return out, nil
}

func newPackage(lp *packages.Package) (*Package, error) {
	moduleDir, err := resolveDir(lp.Module.Dir)
	if err != nil {
		return nil, err
	}
	p := &Package{
		ImportPath: lp.PkgPath,
		Module:     lp.Module.Path,
		ModuleDir:  moduleDir,
		name:       lp.Name,
		fset:       lp.Fset,
		info:       lp.TypesInfo,
		types:      lp.Types,
		oldLang:    lp.Module.GoVersion == "" || version.Compare("go"+lp.Module.GoVersion, "go1.21") < 0,
	}
	if lp.Dir != "" {
		if p.Dir, err = resolveDir(lp.Dir); err != nil {
			return nil, err
		}
	}

	// GoFiles are the files as written; the syntax of a cgo package comes from
	// generated files whose positions do not match the sources, so only syntax
	// whose file name is a plain GoFile is used.
	plain := make(map[string]string, len(lp.GoFiles))
	for _, f := range lp.GoFiles {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		r, err := resolveFile(f)
		if err != nil {
			return nil, err
		}
		plain[f] = r
		p.goFiles = append(p.goFiles, filepath.Base(f))
		if p.Dir == "" {
			p.Dir = filepath.Dir(r)
		}
	}
	for _, af := range lp.Syntax {
		name := lp.Fset.PositionFor(af.Package, false).Filename
		path, ok := plain[name]
		if !ok || importsC(af) {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		p.files = append(p.files, &file{path: path, src: src, ast: af})
	}
	sort.Slice(p.files, func(i, j int) bool { return p.files[i].path < p.files[j].path })
	return p, nil
}

// CompilerFlags returns the flags the compiler needs to build the output of
// Schemata, to be passed through -gcflags. A module whose go.mod declares a
// language version below go1.21 would otherwise reject the generic helper
// calls. The flags are not needed for Single, which adds no generics.
func (p *Plan) CompilerFlags() []string {
	if p.Pkg.oldLang {
		return []string{"-lang=go1.21"}
	}
	return nil
}

// resolveDir makes a directory absolute and resolves its symlinks.
func resolveDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	r, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", dir, err)
	}
	return r, nil
}

// resolveFile resolves the directory of a file but not the file itself: the go
// tool opens a symlinked source file under its place in the package directory,
// and overlays are matched against that path.
func resolveFile(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	dir, err := resolveDir(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}

func importsC(f *ast.File) bool {
	for _, imp := range f.Imports {
		if imp.Path.Value == `"C"` {
			return true
		}
	}
	return false
}
