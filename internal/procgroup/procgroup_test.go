//go:build darwin || linux

package procgroup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func uniqueSleep() string {
	return fmt.Sprintf("%d.%06d", 40000+os.Getpid()%10000, time.Now().UnixNano()%1000000)
}

func sleepers(d string) bool {
	out, _ := exec.Command("pgrep", "-f", "sleep "+d).Output()
	return strings.TrimSpace(string(out)) != ""
}

func killSleepers(t *testing.T, d string) {
	t.Helper()
	t.Cleanup(func() { exec.Command("pkill", "-KILL", "-f", "sleep "+d).Run() })
}

func waitGone(t *testing.T, d string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for sleepers(d) {
		if time.Now().After(deadline) {
			t.Fatalf("a process of the group is still running")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Cancelling kills the child and everything it started.
func TestCancelKillsTheGroup(t *testing.T) {
	d := uniqueSleep()
	killSleepers(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep "+d+" & wait")
	stopped := false
	Configure(cmd, func() { stopped = true })
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, cancel)
	cmd.Wait()
	if !stopped {
		t.Error("onKill was not called")
	}
	waitGone(t, d)
}

// A descendant that outlives the child and keeps its output pipe open must not
// keep Wait from returning: after the delay the pipe is closed.
func TestWaitReturnsEvenIfADescendantHoldsThePipe(t *testing.T) {
	d := uniqueSleep()
	killSleepers(t, d)
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep "+d+" & exit 0")
	var out bytes.Buffer
	cmd.Stdout = &out
	Configure(cmd, nil)

	// Run is bounded here, not only checked afterwards: a Wait that never
	// returns must fail the test instead of blocking it for as long as the
	// descendant sleeps.
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return within 10s although the child exited at once")
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		t.Errorf("err = %v, want nil or ErrWaitDelay", err)
	}
}

func groupExists(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

// Kill returns as soon as the signal is sent; the descendants of a child that
// has exited by itself are still there for a moment. KillAndWait returns when
// the group is gone, so what the caller does next cannot race with their last
// writes.
func TestKillAndWaitReturnsWhenTheGroupIsGone(t *testing.T) {
	for range 30 {
		cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 30 & sleep 30 & exit 0")
		Configure(cmd, nil)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait() // the child is gone, its descendants are not
		if !groupExists(cmd.Process.Pid) {
			t.Fatal("the descendants are not running; the test cannot show anything")
		}
		gone, err := KillAndWait(cmd.Process, 5*time.Second)
		if err != nil || !gone {
			t.Fatalf("KillAndWait = %v, %v", gone, err)
		}
		if groupExists(cmd.Process.Pid) {
			t.Fatal("the group exists after KillAndWait returned")
		}
	}
}

// A group that stays is reported, after the limit, as not gone.
func TestWaitGoneGivesUpOnALivingGroup(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sleep", "30")
	Configure(cmd, nil)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Kill(cmd.Process); cmd.Wait() })

	began := time.Now()
	if WaitGone(cmd.Process.Pid, 100*time.Millisecond) {
		t.Fatal("WaitGone = true for a running group")
	}
	if elapsed := time.Since(began); elapsed < 100*time.Millisecond || elapsed > 3*time.Second {
		t.Errorf("WaitGone took %s, want about its limit of 100ms", elapsed)
	}
	if !WaitGone(1<<30, time.Second) {
		t.Error("WaitGone = false for a group that does not exist")
	}
}
