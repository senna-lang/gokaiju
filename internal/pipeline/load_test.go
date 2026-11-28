package pipeline

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResolvePatterns(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	tests := []struct {
		name string
		in   []string
		want []loadSpec
	}{
		{"whole tree", []string{"./..."}, []loadSpec{{".", "./..."}}},
		{"current dir", []string{"."}, []loadSpec{{".", "."}}},
		{"directory is the origin", []string{"./sub"}, []loadSpec{{"./sub", "."}}},
		{"directory tree", []string{"./sub/..."}, []loadSpec{{"./sub", "./..."}}},
		{"nested directory", []string{"sub/inner"}, []loadSpec{{"sub/inner", "."}}},
		{"import path stays", []string{"example.com/x/y"}, []loadSpec{{".", "example.com/x/y"}}},
		{"missing directory stays", []string{"./nope"}, []loadSpec{{".", "./nope"}}},
		{"order is kept", []string{"./sub", "example.com/x"}, []loadSpec{{"./sub", "."}, {".", "example.com/x"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolvePatterns(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("resolvePatterns(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}
