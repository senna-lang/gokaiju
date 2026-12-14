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
	"github.com/senna-lang/gokaiju/internal/sandbox"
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
	onLine      func(line []byte)
	observation *processObservation
	// trace, if not nil, records sandbox, spawn, process, and cleanup timings.
	// Nil takes no extra clocks.
	trace *soloTrace
}

type processObservation struct {
	exit     int
	terminal string
	normal   bool
	env      []string
}

// CacheEnvironment reproduces the stable portion of the actual process
// environment. Ephemeral variables, when observed, are rejected by the adapter.
func CacheEnvironment(goRoot string, active int, plain bool) []string {
	return (invocation{goRoot: goRoot, active: active, plain: plain}).environ("")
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
		case strings.HasPrefix(kv, mutant.EnvActive+"="), strings.HasPrefix(kv, mutant.EnvCover+"="), strings.HasPrefix(kv, "PWD="), strings.HasPrefix(kv, "GK_SOLO_PROFILE="):
			// GK_SOLO_PROFILE is runner-owned. The parent reads it once per
			// Measure; plain and instrumented children both run without it.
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
	var c *sandbox.Copy
	var err error
	if inv.trace != nil {
		at := time.Now()
		c, err = bin.Pool.Acquire(ctx)
		inv.trace.acquire = time.Since(at)
	} else {
		c, err = bin.Pool.Acquire(ctx)
	}
	if err != nil {
		if ctx.Err() != nil {
			return canceled, 0, nil
		}
		return exitedNonZero, 0, err
	}
	dir := filepath.Join(c.Dir, bin.Rel)
	listing := len(inv.args) == 1 && strings.HasPrefix(inv.args[0], "-test.list=")
	var logPath string
	if bin.Inputs != nil && !listing {
		f, e := os.CreateTemp("", "gokaiju-input-*")
		if e != nil {
			bin.Inputs.Bypass("cannot create input log")
		} else {
			logPath = f.Name()
			defer os.Remove(logPath)
			if e := f.Close(); e != nil {
				bin.Inputs.Bypass("cannot close input log")
			} else {
				inv.args = append(append([]string(nil), inv.args...), "-test.testlogfile="+logPath)
				inv.observation = &processObservation{exit: -1}
			}
		}
	}
	out, elapsed, settled, err := runIn(ctx, bin.Path, filepath.Join(c.Dir, bin.Rel), inv)
	if bin.Inputs != nil && !listing && inv.observation != nil {
		o := inv.observation
		bin.Inputs.Observe(logPath, c.Dir, dir, o.env, inv.active, inv.plain, o.exit, o.terminal, o.normal && err == nil && (out == exitedZero || out == exitedNonZero), settled)
	}
	// Whatever a run that ended by itself left behind must not reach the next
	// run, passing or not: the copy goes back only if its tree is as it was
	// when it was made. A stopped run was cut off, with a process possibly
	// still writing: its copy is thrown away without a look.
	// A group that is not gone yet may still write, so the copy is not looked at.
	if err == nil && settled && (out == exitedZero || out == exitedNonZero) {
		var clean bool
		if inv.trace != nil {
			at := time.Now()
			clean = bin.Pool.Return(c)
			inv.trace.release = time.Since(at)
		} else {
			clean = bin.Pool.Return(c)
		}
		if !clean && bin.Inputs != nil {
			bin.Inputs.Bypass("sandbox inputs changed")
		}
	} else {
		if inv.trace != nil {
			at := time.Now()
			bin.Pool.Discard(c)
			inv.trace.release = time.Since(at)
		} else {
			bin.Pool.Discard(c)
		}
		if bin.Inputs != nil {
			bin.Inputs.Bypass("stopped or unsettled sandbox")
		}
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
	if inv.observation != nil {
		inv.observation.env = cmd.Env
	}
	if inv.output != nil {
		cmd.Stdout = inv.output
		cmd.Stderr = inv.output
	}
	var outputLines *lineWriter
	if inv.testLimits != nil || inv.onLine != nil || inv.observation != nil {
		var emit []func(line []byte)
		if inv.testLimits != nil {
			w := newWatcher(inv.testLimits, func(string) { stopRun() })
			defer w.stop()
			emit = append(emit, w.handleLine)
		}
		if inv.onLine != nil {
			emit = append(emit, inv.onLine)
		}
		if inv.observation != nil {
			emit = append(emit, func(line []byte) {
				if string(line) == "\x16PASS" {
					inv.observation.terminal = "PASS"
				}
				if string(line) == "\x16FAIL" {
					inv.observation.terminal = "FAIL"
				}
			})
		}
		lines := &lineWriter{emit: func(line []byte) {
			for _, f := range emit {
				f(line)
			}
		}}
		outputLines = lines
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
		if inv.trace != nil {
			inv.trace.spawn = time.Since(start)
		}
		if ctx.Err() != nil {
			return canceled, 0, true, nil
		}
		return exitedNonZero, 0, true, err
	}
	if inv.trace != nil {
		// spawn sits inside process. The output reader is another goroutine,
		// so this interval can overlap a marker already observed.
		inv.trace.spawn = time.Since(start)
	}
	waitErr := cmd.Wait()
	if inv.observation != nil && cmd.ProcessState != nil {
		inv.observation.exit = cmd.ProcessState.ExitCode()
		inv.observation.normal = !stopped.Load() && (waitErr == nil || inv.observation.exit == 1) && outputLines != nil && len(outputLines.buf) == 0 && !outputLines.dropping
	}
	elapsed = time.Since(start)
	if inv.trace != nil {
		// Wait has returned, so the output callback has finished writing.
		inv.trace.splitProcess(start, elapsed)
	}
	// The group may still hold processes the test started and abandoned. They
	// are killed and waited for: until they are gone they may write to the
	// copy, which is looked at next. A group that does not go away within the
	// limit leaves the copy unsettled.
	if inv.trace != nil {
		at := time.Now()
		settled, _ = procgroup.KillAndWait(cmd.Process, groupGoneLimit)
		inv.trace.cleanup = time.Since(at)
	} else {
		settled, _ = procgroup.KillAndWait(cmd.Process, groupGoneLimit)
	}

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
