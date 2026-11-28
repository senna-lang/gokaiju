//go:build darwin || linux

// Package procgroup runs a child process in a process group of its own and
// stops the whole group, not only the child.
//
// A child such as the go command or a test binary starts processes of its own
// (the compiler, the linker, helpers a test launched). Cancelling with
// exec.CommandContext alone kills only the child and leaves those running, and
// a grandchild that holds the child's output pipe even keeps Wait from
// returning. Putting the child in its own group (Setpgid) and sending SIGKILL
// to the negative PID reaches all of them. Targets are darwin and linux.
package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// waitDelay is how long Wait waits for output pipes after the child is gone or
// was killed.
const waitDelay = 2 * time.Second

// Configure makes cmd start in a new process group and, when its context is
// done, kill the whole group. onKill, if not nil, is called just before the
// kill, so the caller can tell a run that was stopped from one that ended by
// itself. Call it before Start, on a command made with exec.CommandContext.
// Wait may return exec.ErrWaitDelay for a child that succeeded.
func Configure(cmd *exec.Cmd, onKill func()) {
	// A descendant that left the group (or one that outlives its parent) and
	// holds an output pipe would keep Wait from returning: after the delay
	// the pipe is closed. Wait then returns exec.ErrWaitDelay, and only if
	// the child itself had succeeded.
	cmd.WaitDelay = waitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if onKill != nil {
			onKill()
		}
		return Kill(cmd.Process)
	}
}

// Kill sends SIGKILL to the whole process group of p, which Setpgid made equal
// to its PID. A group that is already gone is not an error.
func Kill(p *os.Process) error {
	err := syscall.Kill(-p.Pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return p.Kill()
}

// KillAndWait is Kill, then WaitGone. It reports whether the group is gone.
func KillAndWait(p *os.Process, limit time.Duration) (gone bool, err error) {
	if err := Kill(p); err != nil {
		return false, err
	}
	return WaitGone(p.Pid, limit), nil
}

// WaitGone polls until no process of the group pgid is left, for at most
// limit, and reports whether the group is gone. SIGKILL is delivered
// asynchronously and the dying processes are visible for a moment after Kill
// returns: a caller that looks at what the group left behind (files it was
// writing) must wait for this first. Any answer of kill(2) other than "no such
// process" counts as not gone.
func WaitGone(pgid int, limit time.Duration) bool {
	const poll = 2 * time.Millisecond
	deadline := time.Now().Add(limit)
	for {
		if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(poll)
	}
}
