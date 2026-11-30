package ooze_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/gtramontina/ooze"
	"github.com/gtramontina/ooze/viruses/arithmetic"
	"github.com/gtramontina/ooze/viruses/comparison"
	"github.com/gtramontina/ooze/viruses/comparisoninvert"
)

func TestMutation(t *testing.T) {
	targetRoot := absoluteEnvPath(t, "BENCH_TARGET_ROOT")
	pkg := requiredEnv(t, "BENCH_TARGET_PKG")
	binary := absoluteEnvPath(t, "BENCHCMP_BINARY")
	records := absoluteEnvPath(t, "BENCH_OOZE_RECORDS")

	relativePackage := strings.TrimPrefix(pkg, "./")
	if pkg != "." && (!strings.HasPrefix(pkg, "./") || !filepath.IsLocal(relativePackage) || strings.Contains(relativePackage, "...")) {
		t.Fatalf("BENCH_TARGET_PKG must select one local package (. or ./path), got %q", pkg)
	}
	packageDir := filepath.Join(targetRoot, relativePackage)
	info, err := os.Stat(packageDir)
	if err != nil {
		t.Fatalf("open target package: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("target package is not a directory: %s", packageDir)
	}

	timeout := os.Getenv("BENCH_MUTANT_TIMEOUT")
	if timeout == "" {
		timeout = "30s"
	}
	rejectWhitespace(t, "BENCH_MUTANT_TIMEOUT", timeout)
	duration, err := time.ParseDuration(timeout)
	if err != nil || duration <= 0 {
		t.Fatalf("BENCH_MUTANT_TIMEOUT must be a positive duration, got %q", timeout)
	}

	ignored, err := ignoredPackagePaths(targetRoot, packageDir)
	if err != nil {
		t.Fatalf("select target package sources: %v", err)
	}
	command := strings.Join([]string{
		binary, "external-test",
		"-baseline", targetRoot,
		"-pkg", pkg,
		"-out", records,
		"-timeout", timeout,
	}, " ")

	ooze.Release(t,
		ooze.WithRepositoryRoot(targetRoot),
		ooze.WithTestCommand(command),
		ooze.Parallel(),
		ooze.WithMinimumThreshold(0),
		ooze.WithViruses(arithmetic.New(), comparison.New(), comparisoninvert.New()),
		ooze.IgnoreSourceFiles(ignored...),
	)
}

func requiredEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required", name)
	}
	rejectWhitespace(t, name, value)
	return value
}

func absoluteEnvPath(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(requiredEnv(t, name))
	if err != nil {
		t.Fatalf("resolve %s: %v", name, err)
	}
	rejectWhitespace(t, name, path)
	return path
}

func rejectWhitespace(t *testing.T, name, value string) {
	t.Helper()
	// Ooze's WithTestCommand splits on spaces and does not interpret quoting.
	if strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		t.Fatalf("%s contains unsupported whitespace: Ooze WithTestCommand cannot quote arguments", name)
	}
}

func ignoredPackagePaths(root, packageDir string) ([]string, error) {
	var patterns []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("resolve source path %q: %w", path, err)
		}
		// Upstream matches GoSourceFile.String(): root-relative, slash-separated,
		// without a leading './'. Ignore other directories as entire subtrees.
		pattern := "^" + regexp.QuoteMeta(filepath.ToSlash(relative))
		if entry.IsDir() {
			if path == packageDir || strings.HasPrefix(packageDir, path+string(filepath.Separator)) {
				return nil
			}
			patterns = append(patterns, pattern+"/")
			return filepath.SkipDir
		}
		if filepath.Dir(path) != packageDir || !entry.Type().IsRegular() {
			patterns = append(patterns, pattern+"$")
		}
		return nil
	})
	return patterns, err
}
