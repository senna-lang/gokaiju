package cacheprobe

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProbe(t *testing.T) {
	found := false
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "-test.testlogfile=") {
			found = true
		}
	}
	if want := os.Getenv("CACHE_EXPECT_LOG"); want != "" && found != (want == "yes") {
		t.Fatalf("input log argument = %v, want %s", found, want)
	}
	switch os.Getenv("CACHE_PROBE_MODE") {
	case "fail":
		t.Fatal("ordinary failure")
	case "panic":
		panic("abnormal completion")
	case "exit0":
		os.Exit(0)
	case "exit1":
		os.Exit(1)
	case "exit2":
		os.Exit(2)
	case "signal":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "timeout":
		time.Sleep(time.Minute)
	case "dirty":
		if err := os.WriteFile("leftover", []byte("dirty"), 0o600); err != nil {
			t.Fatal(err)
		}
	case "generated":
		if err := os.WriteFile("generated", []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile("generated"); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove("generated"); err != nil {
			t.Fatal(err)
		}
	}
}
