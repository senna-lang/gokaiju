package pipeline

import "testing"

// The cases of cmd/go's TestPkgDefaultExecName (module mode) with ".test"
// added, plus import path shapes of real modules.
func TestTestBinaryName(t *testing.T) {
	tests := []struct {
		importPath string
		want       string
	}{
		{"example.com/mycmd", "mycmd.test"},
		{"example.com/mycmd/v0", "v0.test"},
		{"example.com/mycmd/v1", "v1.test"},
		{"example.com/mycmd/v2", "mycmd.test"},
		{"example.com/mycmd/v3", "mycmd.test"},
		{"example.com/mycmd/v10", "mycmd.test"},
		{"mycmd", "mycmd.test"},
		{"mycmd/v0", "v0.test"},
		{"mycmd/v2", "mycmd.test"},
		{"v0", "v0.test"},
		{"v1", "v1.test"},
		{"v2", "v2.test"}, // a single element is the name itself
		{"example.com/m/v05", "v05.test"},
		{"example.com/m/v", "v.test"},
		{"example.com/m/v2x", "v2x.test"},
		{"gopkg.in/yaml.v3", "yaml.v3.test"},
		{"github.com/spf13/cobra", "cobra.test"},
		{"github.com/spf13/cobra/doc", "doc.test"},
		{"github.com/user/repo/v2/sub", "sub.test"},
	}
	for _, tt := range tests {
		t.Run(tt.importPath, func(t *testing.T) {
			if got := testBinaryName(tt.importPath); got != tt.want {
				t.Errorf("testBinaryName(%q) = %q, want %q", tt.importPath, got, tt.want)
			}
		})
	}
}
