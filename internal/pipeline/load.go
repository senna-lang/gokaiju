package pipeline

// Responsibilities of this file: turning the package arguments of the command
// line into packages the schemata package can load.
//
// An argument that names a directory (optionally ending in "/...") is loaded
// with that directory as the origin. This is what lets `gokaiju ./testdata/x`
// work from the repository root when testdata/x is a module of its own: the go
// command refuses to list a package of another module from the outside, but
// resolves it from the inside. Any other argument (an import path, "...") is
// resolved from the current directory.

import (
	"fmt"
	"os"
	"strings"

	"github.com/senna-lang/gokaiju/internal/schemata"
)

// loadSpec is one call of schemata.Load: the directory packages are resolved
// from and the pattern resolved there.
type loadSpec struct {
	dir     string
	pattern string
}

// resolvePatterns maps each command-line argument to a loadSpec, keeping the
// order.
func resolvePatterns(patterns []string) []loadSpec {
	specs := make([]loadSpec, 0, len(patterns))
	for _, p := range patterns {
		base, recursive := strings.CutSuffix(p, "/...")
		if isDir(base) {
			pattern := "."
			if recursive {
				pattern = "./..."
			}
			specs = append(specs, loadSpec{dir: base, pattern: pattern})
			continue
		}
		specs = append(specs, loadSpec{dir: ".", pattern: p})
	}
	return specs
}

func isDir(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// loadPackages loads every pattern and returns the distinct packages in
// argument order. All packages must belong to one module, because the report
// names a single module.
func loadPackages(patterns []string) ([]*schemata.Package, error) {
	var pkgs []*schemata.Package
	seen := make(map[string]bool)
	for _, spec := range resolvePatterns(patterns) {
		loaded, err := schemata.Load(spec.dir, []string{spec.pattern})
		if err != nil {
			return nil, err
		}
		for _, p := range loaded {
			if seen[p.Dir] {
				continue
			}
			seen[p.Dir] = true
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("no packages match %s", strings.Join(patterns, " "))
	}
	for _, p := range pkgs[1:] {
		if p.ModuleDir != pkgs[0].ModuleDir {
			return nil, fmt.Errorf("packages from more than one module (%s and %s); run gokaiju once per module", pkgs[0].Module, p.Module)
		}
	}
	return pkgs, nil
}
