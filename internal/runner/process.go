//go:build darwin || linux

// Process execution for the runner: start one test binary invocation in a
// copy of the module and in a process group of its own, bound it by a time
// limit, and make sure nothing it started outlives it.
//
// Responsibilities:
//   - borrow a copy of the module from the binary's sandbox pool for the
//     duration of the run and run with the package directory inside that copy
//     as the working directory, so that no two processes that run at the same
//     time share a directory;
//   - give the copy back after a run that ended by itself, passing or failing,
//     only if the copy's tree is as it was when it was made (a crash skips the
//     test's cleanup, and a test may keep a file on purpose); throw it away
//     after a run that we stopped (time limit or cancellation), which was cut
//     off with a process possibly still writing, and let the pool make a fresh
//     one;
//   - put the child in a new process group and kill the whole group (negative
//     PID, SIGKILL) on timeout or context cancellation, so grandchildren such
//     as a `sleep` started by a test do not survive;
//   - also kill the group after a normal exit, for processes the test left
//     behind;
//   - stop a run when a top-level test has run past the limit of its own (the
//     run is then timed out like one that exceeded the limit of the whole run);
//   - tell a run that exited by itself from one that was stopped by us.
//
// Output of the child is discarded unless the caller passes a file, so the
// runner never buffers it in memory and no pipe can be held open by a
// grandchild. A run that is watched (see events.go) reads its standard output
// line by line as it arrives and keeps nothing of it.

package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/procgroup"
)

// outcome is how one invocation of the test binary ended.
type outcome int

const (
	// exitedZero: the process exited with status 0.
	exitedZero outcome = iota
	// exitedNonZero: the process exited with another status, or died on a
	// signal it was not sent by us.
	exitedNonZero
	// timedOut: the time limit expired and we killed the process group.
	timedOut
	// canceled: the context was cancelled and we killed the process group.
	canceled
)

// invocation is one run of the test binary.
type invocation struct {
	args   []string
	active int           // value of mutant.EnvActive
	cover  string        // value of mutant.EnvCover, "" for none
	limit  time.Duration // wall-clock limit
	output *os.File      // receives stdout and stderr; nil discards them
	plain  bool          // no gokaiju variables at all
	goRoot string        // GOROOT whose bin goes first in PATH; "" for none
	// testLimits, if not nil, gives the time a top-level test may run before
	// the run is stopped (see events.go); ok is false for a test without one.
	testLimits func(test string) (limit time.Duration, ok bool)
	// onLine, if not nil, is called with each line of standard output.
	onLine func(line []byte)
}

// environ returns the environment of the child for a run in dir: ours without
// any gokaiju variable, PWD set to dir and the toolchain's bin first in PATH
// (both as `go test` does), plus the gokaiju variables this invocation asks
// for.
func (inv invocation) environ(dir string) []string {
	env := make([]string, 0, len(os.Environ())+4)
	path := ""
	for _, kv := range os.Environ() {
		switch {
		case strings.HasPrefix(kv, mutant.EnvActive+"="), strings.HasPrefix(kv, mutant.EnvCover+"="), strings.HasPrefix(kv, "PWD="):
		case strings.HasPrefix(kv, "PATH="):
			path = strings.TrimPrefix(kv, "PATH=")
		default:
			env = append(env, kv)
		}
	}
	env = append(env, "PWD="+dir)
	if path = prependPath(inv.goRoot, path); path != "" {
		env = append(env, "PATH="+path) // never an empty PATH= where there was none
	}
	if !inv.plain {
		env = append(env, mutant.EnvActive+"="+strconv.Itoa(inv.active))
		if inv.cover != "" {
			env = append(env, mutant.EnvCover+"="+inv.cover)
		}
	}
	return env
}

// prependPath puts goRoot/bin first in a PATH value, unless it is first
// already or goRoot is empty.
func prependPath(goRoot, path string) string {
	if goRoot == "" {
		return path
	}
	bin := filepath.Join(goRoot, "bin")
	if path == bin || strings.HasPrefix(path, bin+string(os.PathListSeparator)) {
		return path
	}
	if path == "" {
		return bin
	}
	return bin + string(os.PathListSeparator) + path
}

// groupGoneLimit is how long to wait for the processes a run left behind to
// disappear after they were killed.
const groupGoneLimit = time.Second

// run executes inv against bin in a copy of the module and waits for it. The
// error is non-nil only when no copy could be made or the process could not be
// started.
func run(ctx context.Context, bin Binary, inv invocation) (outcome, time.Duration, error) {
	if bin.Pool == nil {
		return exitedNonZero, 0, errors.New("binary has no sandbox pool")
	}
	c, err := bin.Pool.Acquire(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return canceled, 0, nil
		}
		return exitedNonZero, 0, err
	}
	out, elapsed, settled, err := runIn(ctx, bin.Path, filepath.Join(c.Dir, bin.Rel), inv)
	// Whatever a run that ended by itself left behind must not reach the next
	// run, passing or not: the copy goes back only if its tree is as it was
	// when it was made. A stopped run was cut off, with a process possibly
	// still writing: its copy is thrown away without a look.
	// A group that is not gone yet may still write, so the copy is not looked at.
	if err == nil && settled && (out == exitedZero || out == exitedNonZero) {
		bin.Pool.Return(c)
	} else {
		bin.Pool.Discard(c)
	}
	return out, elapsed, err
}

// runIn starts the binary with dir as its working directory.
func runIn(ctx context.Context, path, dir string, inv invocation) (out outcome, elapsed time.Duration, settled bool, err error) {
	tctx, stop := context.WithTimeout(ctx, inv.limit)
	defer stop()
	// A test that runs past its own limit cancels rctx, which stops the run
	// the way the limit of the whole run does.
	rctx, stopRun := context.WithCancel(tctx)
	defer stopRun()

	cmd := exec.CommandContext(rctx, path, inv.args...)
	cmd.Dir = dir
	cmd.Env = inv.environ(dir)
	if inv.output != nil {
		cmd.Stdout = inv.output
		cmd.Stderr = inv.output
	}
	if inv.testLimits != nil || inv.onLine != nil {
		var emit []func(line []byte)
		if inv.testLimits != nil {
			w := newWatcher(inv.testLimits, func(string) { stopRun() })
			defer w.stop()
			emit = append(emit, w.handleLine)
		}
		if inv.onLine != nil {
			emit = append(emit, inv.onLine)
		}
		lines := &lineWriter{emit: func(line []byte) {
			for _, f := range emit {
				f(line)
			}
		}}
		if inv.output != nil {
			cmd.Stdout = io.MultiWriter(inv.output, lines)
		} else {
			cmd.Stdout = lines
		}
	}
	var stopped atomic.Bool
	procgroup.Configure(cmd, func() { stopped.Store(true) })

	start := time.Now()
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return canceled, 0, true, nil
		}
		return exitedNonZero, 0, true, err
	}
	waitErr := cmd.Wait()
	elapsed = time.Since(start)
	// The group may still hold processes the test started and abandoned. They
	// are killed and waited for: until they are gone they may write to the
	// copy, which is looked at next. A group that does not go away within the
	// limit leaves the copy unsettled.
	settled, _ = procgroup.KillAndWait(cmd.Process, groupGoneLimit)

	switch {
	case stopped.Load() && ctx.Err() != nil:
		return canceled, elapsed, settled, nil
	case stopped.Load():
		return timedOut, elapsed, settled, nil
	case waitErr == nil, errors.Is(waitErr, exec.ErrWaitDelay):
		// ErrWaitDelay: the process exited with status 0 but a descendant
		// kept its output open.
		return exitedZero, elapsed, settled, nil
	default:
		return exitedNonZero, elapsed, settled, nil
	}
}
