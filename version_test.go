package main

import (
	"bytes"
	"context"
	"runtime/debug"
	"testing"
)

// --version needs no package and prints one line on standard output.
func TestVersionFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--version"}, &stdout, &stderr)
	want := "gokaiju " + version() + "\n"
	if code != exitOK || stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("run(--version) = %d, stdout %q, stderr %q; want 0, %q, nothing", code, stdout.String(), stderr.String(), want)
	}
}

func TestVersionOf(t *testing.T) {
	tests := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"installed with go install", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}, "v0.1.0"},
		{"built without a version", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "(devel)"},
		{"version not recorded", &debug.BuildInfo{}, "(devel)"},
		{"no build information", nil, "(devel)"},
	}
	for _, tt := range tests {
		if got := versionOf(tt.info); got != tt.want {
			t.Errorf("%s: versionOf = %q, want %q", tt.name, got, tt.want)
		}
	}
}
