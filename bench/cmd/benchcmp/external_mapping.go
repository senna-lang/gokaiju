package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// externalSources is deliberately limited to one package's immediate non-test
// Go files. Neither an external report nor the Ooze observer can make it read
// arbitrary paths or scan the rest of a repository.
type externalSources struct {
	root   string
	roots  []string
	pkgDir string
	files  map[string][]byte
}

func loadExternalSources(root, pkg string) (*externalSources, error) {
	return loadExternalSourcesWithBaseline(root, pkg, nil)
}

// Only an Ooze materialization may link unchanged files back to the exact
// already-approved baseline path. Baseline loading itself remains strict.
func loadExternalSourcesWithBaseline(root, pkg string, baseline *externalSources) (*externalSources, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	p := strings.ReplaceAll(pkg, `\`, "/")
	if p != "." && !strings.HasPrefix(p, "./") {
		return nil, fmt.Errorf("package must be . or ./relative/package, got %q", pkg)
	}
	p = strings.TrimPrefix(p, "./")
	if strings.ContainsAny(p, "\x00*[]") || strings.Contains(p, "...") || hasExternalTraversal(p) || path.IsAbs(p) {
		return nil, fmt.Errorf("package must select one package inside the module, got %q", pkg)
	}
	p = path.Clean(p)
	if baseline != nil && p != baseline.pkgDir {
		return nil, fmt.Errorf("observed package %q differs from baseline package %q", p, baseline.pkgDir)
	}
	dir := filepath.Join(real, filepath.FromSlash(p))
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if realDir != dir {
		return nil, fmt.Errorf("package directory contains a symlink: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	s := &externalSources{root: real, roots: []string{filepath.ToSlash(abs), filepath.ToSlash(real)}, pkgDir: p, files: map[string][]byte{}}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		filename := filepath.Join(dir, name)
		rel := path.Join(p, name)
		if info.Mode()&os.ModeSymlink != 0 && baseline != nil {
			before, approved := baseline.files[rel]
			expected := filepath.Join(baseline.root, filepath.FromSlash(rel))
			resolved, resolveErr := filepath.EvalSymlinks(filename)
			if resolveErr != nil {
				return nil, resolveErr
			}
			if !approved || resolved != expected {
				return nil, fmt.Errorf("source symlink does not resolve to its approved baseline source: %s", filename)
			}
			baselineInfo, statErr := os.Lstat(expected)
			if statErr != nil {
				return nil, statErr
			}
			if !baselineInfo.Mode().IsRegular() {
				return nil, fmt.Errorf("approved baseline source is no longer a regular file: %s", expected)
			}
			linked, readErr := os.ReadFile(expected)
			if readErr != nil {
				return nil, readErr
			}
			if !bytes.Equal(linked, before) {
				return nil, fmt.Errorf("linked baseline source changed after approval: %s", filename)
			}
			s.files[rel] = linked
			continue
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("source is not a regular file: %s", filename)
		}
		src, err := os.ReadFile(filename)
		if err != nil {
			return nil, err
		}
		s.files[path.Join(p, name)] = src
	}
	if len(s.files) == 0 {
		return nil, fmt.Errorf("no non-test Go sources in %s", dir)
	}
	return s, nil
}

func hasExternalTraversal(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func (s *externalSources) sourcePath(name, tool string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	if name == "" || strings.ContainsRune(name, '\x00') || hasExternalTraversal(name) {
		return "", fmt.Errorf("unsafe source path %q", name)
	}
	if tool == "avito" {
		name = strings.TrimSuffix(name, ".original")
		// v2.3.1 uses tmpDir + "/" + file + ".original". file can
		// itself be absolute, hence the doubled slash before a module root.
		parts := strings.Split(name, "/")
		for i, part := range parts {
			if strings.HasPrefix(part, "go-mutesting-") && i+1 < len(parts) {
				name = strings.Join(parts[i+1:], "/")
				break
			}
		}
	}
	name = path.Clean(name)
	if path.IsAbs(name) {
		for _, root := range s.roots {
			if strings.HasPrefix(name, root+"/") {
				rel := strings.TrimPrefix(name, root+"/")
				if _, ok := s.files[rel]; ok {
					return rel, nil
				}
			}
		}
		return "", fmt.Errorf("source path is outside the target package/module: %q", name)
	}
	if len(name) >= 2 && name[1] == ':' {
		return "", fmt.Errorf("foreign absolute source path %q", name)
	}
	if _, ok := s.files[name]; ok {
		return name, nil
	}
	if rel := path.Join(s.pkgDir, name); !strings.Contains(name, "/") {
		if _, ok := s.files[rel]; ok {
			return rel, nil
		}
	}
	return "", fmt.Errorf("source path is not an immediate target-package source: %q", name)
}

// A match must be the formatter output of exactly one existing canonical
// mutation. Locate that operator in the unformatted baseline so report keys
// retain its original coordinates, even when formatting adds go:build lines.
func exactExternalMutation(filename string, baseline, original, mutated []byte) (key, error) {
	formattedBaseline, err := format.Source(baseline)
	if err != nil {
		return key{}, fmt.Errorf("format baseline source: %w", err)
	}
	formattedOriginal, err := format.Source(original)
	if err != nil {
		return key{}, fmt.Errorf("format original source: %w", err)
	}
	formattedMutated, err := format.Source(mutated)
	if err != nil {
		return key{}, fmt.Errorf("format mutated source: %w", err)
	}
	if !bytes.Equal(formattedBaseline, formattedOriginal) || !externalBuildCommentsAllowed(original, baseline, formattedBaseline) {
		return key{}, fmt.Errorf("reported original source does not match the formatted baseline")
	}
	base, bok := externalTokens(formattedBaseline)
	positions, pok := externalTokens(baseline)
	after, mok := externalTokens(formattedMutated)
	if !bok || !pok || !mok {
		return key{}, fmt.Errorf("source contains invalid Go tokens")
	}
	if len(base) != len(positions) {
		return key{}, fmt.Errorf("formatter changes baseline token count; original coordinates cannot be preserved")
	}
	if len(base) != len(after) {
		return key{}, fmt.Errorf("mutation changes token count (%d to %d), not one operator", len(base), len(after))
	}
	changed := -1
	for i := range base {
		if base[i].tok != positions[i].tok {
			return key{}, fmt.Errorf("formatter changes baseline token kinds; original coordinates cannot be preserved")
		}
		if base[i].tok != after[i].tok || base[i].lit != after[i].lit {
			if changed >= 0 {
				return key{}, fmt.Errorf("mutation changes multiple tokens")
			}
			changed = i
		}
	}
	if changed < 0 {
		return key{}, fmt.Errorf("mutation changes no Go tokens")
	}
	offset := positions[changed].off
	line := bytes.Count(baseline[:offset], []byte{'\n'}) + 1
	column := offset - bytes.LastIndexByte(baseline[:offset], '\n')
	var matches []key
	for typ, table := range replacements {
		if table[base[changed].tok.String()] != after[changed].tok.String() {
			continue
		}
		candidate, err := mutate(filename, baseline, line, column, typ)
		if err != nil {
			continue
		}
		formattedCandidate, formatErr := format.Source(candidate)
		if formatErr == nil && bytes.Equal(formattedCandidate, formattedMutated) && externalBuildCommentsAllowed(mutated, candidate, formattedCandidate) {
			matches = append(matches, key{File: filename, Line: line, Column: column, Type: typ})
		}
	}
	if len(matches) != 1 {
		return key{}, fmt.Errorf("replacement %s to %s is not exactly one supported five-family transformation", base[changed].tok, after[changed].tok)
	}
	return matches[0], nil
}

func externalTokens(src []byte) ([]tokLit, bool) {
	tokens, ok := scanTokens(src)
	out := tokens[:0]
	for _, tok := range tokens {
		// Ignore separators only while locating the changed operator. The
		// complete formatted candidate comparison still validates their syntax.
		if tok.tok != token.SEMICOLON {
			out = append(out, tok)
		}
	}
	return out, ok
}

func externalBuildComments(src []byte) string {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, nil, scanner.ScanComments)
	var comments []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.COMMENT && strings.HasPrefix(lit, "//") {
			fields := strings.Fields(strings.TrimPrefix(lit, "//"))
			if len(fields) > 0 && (fields[0] == "go:build" || fields[0] == "+build") {
				comments = append(comments, strings.Join(fields, " "))
			}
		}
	}
	return strings.Join(comments, "\x00")
}

// go/format may add equivalent go:build lines, but can also reconcile stale
// legacy constraints. Permit only the exact raw or formatter-produced sets.
func externalBuildCommentsAllowed(src, expected, formattedExpected []byte) bool {
	got := externalBuildComments(src)
	return got == externalBuildComments(expected) || got == externalBuildComments(formattedExpected)
}

// Gomu reports node.Pos(), not the operator's position, and only operator text
// for these native types. Resolve that native encoding against the AST first;
// type names alone never establish transformation equivalence.
func mapGomuMutation(filename string, src []byte, m gomuExternalMutant) (key, error) {
	var kind opKind
	switch m.Type {
	case "arithmetic_binary":
		if !strings.Contains(" + - * / % ", " "+m.Original+" ") {
			return key{}, fmt.Errorf("arithmetic native type has non-arithmetic original %q", m.Original)
		}
		kind = kindBinary
	case "conditional_binary":
		if !strings.Contains(" == != < <= > >= ", " "+m.Original+" ") {
			return key{}, fmt.Errorf("conditional native type has non-comparison original %q", m.Original)
		}
		kind = kindBinary
	case "arithmetic_incdec":
		kind = kindIncDec
	case "invert_negatives":
		kind = kindUnary
	default:
		return key{}, fmt.Errorf("native mutation type %q does not encode a supported operator-only edit", m.Type)
	}
	supported := false
	for typ, table := range replacements {
		if kindOf[typ] == kind && table[m.Original] == m.Mutated && m.Mutated != "" {
			supported = true
		}
	}
	if !supported {
		return key{}, fmt.Errorf("replacement %q to %q is not exactly a supported five-family operator replacement", m.Original, m.Mutated)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return key{}, err
	}
	var positions []token.Position
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			return true
		}
		p := fset.Position(n.Pos())
		if p.Line != m.Line || p.Column != m.Column {
			return true
		}
		var pos token.Pos
		var op token.Token
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if kind != kindBinary {
				return true
			}
			pos, op = x.OpPos, x.Op
		case *ast.UnaryExpr:
			if kind != kindUnary {
				return true
			}
			pos, op = x.OpPos, x.Op
		case *ast.IncDecStmt:
			if kind != kindIncDec {
				return true
			}
			pos, op = x.TokPos, x.Tok
		default:
			return true
		}
		if op.String() == m.Original {
			positions = append(positions, fset.Position(pos))
		}
		return true
	})
	if len(positions) != 1 {
		return key{}, fmt.Errorf("native node location %d:%d with original %q resolves to %d operators (ambiguous or wrong original)", m.Line, m.Column, m.Original, len(positions))
	}
	p := positions[0]
	changed, err := replaceToken(filename, src, p.Offset, m.Original, m.Mutated, p.Line, p.Column)
	if err != nil {
		return key{}, err
	}
	return exactExternalMutation(filename, src, src, changed)
}
