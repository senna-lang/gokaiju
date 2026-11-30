//go:build darwin || linux

package runner

import (
	"context"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/resultcache"
)

func TestCacheRunnerAdmission(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		admit bool
	}{{"", true}, {"fail", true}, {"panic", false}, {"exit0", false}, {"exit1", false}, {"exit2", false}, {"signal", false}, {"timeout", false}, {"dirty", false}, {"generated", false}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("CACHE_PROBE_MODE", tc.mode)
			t.Setenv("CACHE_EXPECT_LOG", "yes")
			bin := build(t, "cacheprobe")
			mod := module(t, "cacheprobe", ".")
			bin.Inputs = resultcache.NewCollector(mod.dir, t.TempDir())
			limit := 10 * time.Second
			if tc.mode == "timeout" {
				limit = 200 * time.Millisecond
			}
			if _, err := execute(context.Background(), bin, request{args: runArgs(nil), limit: limit}); err != nil {
				t.Fatal(err)
			}
			_, reason := bin.Inputs.Snapshot()
			if (reason == "") != tc.admit {
				t.Fatalf("mode %q admission = %v (%s), want %v", tc.mode, reason == "", reason, tc.admit)
			}
		})
	}
}

func TestCacheRunnerDoesNotTrackWithoutOptIn(t *testing.T) {
	t.Setenv("CACHE_EXPECT_LOG", "no")
	t.Setenv("CACHE_PROBE_MODE", "")
	bin := build(t, "cacheprobe")
	r, err := execute(context.Background(), bin, request{args: runArgs(nil), limit: 10 * time.Second, capture: captureTail})
	if err != nil || r.outcome != exitedZero {
		t.Fatalf("no-cache process: %v, %v, %s", r.outcome, err, r.tail)
	}
}

func TestCacheRunnerListingNeedsNoLog(t *testing.T) {
	t.Setenv("CACHE_EXPECT_LOG", "yes")
	t.Setenv("CACHE_PROBE_MODE", "")
	bin := build(t, "cacheprobe")
	mod := module(t, "cacheprobe", ".")
	bin.Inputs = resultcache.NewCollector(mod.dir, t.TempDir())
	if _, err := execute(context.Background(), bin, request{args: []string{"-test.list=.*"}, limit: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(context.Background(), bin, request{args: runArgs(nil), limit: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if _, reason := bin.Inputs.Snapshot(); reason != "" {
		t.Fatalf("listing poisoned complete run: %s", reason)
	}
}
