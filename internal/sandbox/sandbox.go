//go:build darwin || linux

// Package sandbox gives each test process a copy of the whole module to run
// in.
//
// Test binaries run with the package directory as their working directory,
// and tests write there: a fixed file name is enough for two processes that
// share the directory to break each other, with or without a mutant. A failure
// of that kind would be counted as a detected mutant, so processes that run at
// the same time must never share a directory. A copy holds the whole module
// (not just the package), because tests also read files of their siblings and
// parents (testdata, go.mod, .git).
//
// A Pool makes copies on demand, at most as many as its limit, and lends each
// to one borrower at a time. A copy a borrower returns is reused. A copy that
// must not be reused, because a run was stopped half way and left the
// directory in an unknown state, is discarded and replaced by a fresh one on a
// later Acquire. A copy is lent again after a run only if its tree is exactly
// as it was when the copy was made (Return; see snapshot.go): what a run leaves
// behind, passing or failing, must not reach the next one.
//
// Copying uses the clone facility of the file system when there is one
// (`cp -c` on macOS, `cp --reflink=auto` on Linux), which makes a copy cheap
// on APFS, btrfs and XFS and an ordinary copy elsewhere. Everything is copied,
// .git included, and symbolic links stay links.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// Copy is one copy of the module.
type Copy struct {
	// Dir is the root of the copy: the counterpart of the module directory.
	Dir string
	// snap is the tree as it was when the copy was made. It is never retaken.
	snap Snapshot
}

// Stats is what a pool did.
type Stats struct {
	// Copies is the number of copies made, CopyTime the time they took.
	Copies   int
	CopyTime time.Duration
	// Compares is the number of times a returned copy's tree was compared
	// with its snapshot (Return), CompareTime the time that took, the walks
	// included. Snapshots of new copies are in CopyTime.
	Compares    int
	CompareTime time.Duration
	// Discards is the number of copies thrown away.
	Discards int
}

// Pool lends copies of one module directory.
type Pool struct {
	src  string
	root string
	// slots holds one token per borrowed or being-made copy; its capacity is
	// the limit on copies in use.
	slots chan struct{}

	mu     sync.Mutex
	free   []*Copy
	all    map[*Copy]struct{}
	next   int
	closed bool
	stats  Stats
}

// NewPool returns a pool that copies moduleDir into directories below root,
// with at most limit copies in use at once (at least 1). Nothing is copied
// before the first Acquire.
func NewPool(moduleDir, root string, limit int) *Pool {
	return &Pool{
		src:   moduleDir,
		root:  root,
		slots: make(chan struct{}, max(limit, 1)),
		all:   make(map[*Copy]struct{}),
	}
}

// Acquire lends a copy, making one if none is free and fewer than the limit
// exist. At the limit it waits for a Return or Discard, or for ctx. Every
// successful Acquire must be matched by a Return or a Discard.
func (p *Pool) Acquire(ctx context.Context) (*Copy, error) {
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		<-p.slots
		return nil, errPoolClosed
	}
	if n := len(p.free); n > 0 {
		c := p.free[n-1]
		p.free = p.free[:n-1]
		p.mu.Unlock()
		return c, nil
	}
	p.next++
	dir := filepath.Join(p.root, "copy-"+strconv.Itoa(p.next))
	p.mu.Unlock()

	began := time.Now()
	if err := copyTreeFunc(ctx, p.src, dir); err != nil {
		os.RemoveAll(dir)
		<-p.slots
		return nil, err
	}
	snap, err := Take(dir)
	if err != nil {
		os.RemoveAll(dir)
		<-p.slots
		return nil, err
	}
	c := &Copy{Dir: dir, snap: snap}
	p.mu.Lock()
	// Close may have run while the copy was being made; it did not know of
	// this one, so it is removed here.
	if p.closed {
		p.mu.Unlock()
		os.RemoveAll(dir)
		<-p.slots
		return nil, errPoolClosed
	}
	p.all[c] = struct{}{}
	p.stats.Copies++
	p.stats.CopyTime += time.Since(began)
	p.mu.Unlock()
	return c, nil
}

// Stats returns what the pool has done so far.
func (p *Pool) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// Return gives c back after a run that ended by itself, passing or failing:
// the copy is lent again if its tree is exactly as it was when it was made, and
// discarded if not or if it cannot be listed. The reference is never retaken:
// a file that a run kept is not accepted as the new normal.
// It returns whether the copy was clean and reusable.
func (p *Pool) Return(c *Copy) bool {
	began := time.Now()
	now, err := Take(c.Dir)
	same := err == nil && c.snap.Equal(now)
	p.mu.Lock()
	p.stats.Compares++
	p.stats.CompareTime += time.Since(began)
	p.mu.Unlock()
	if same {
		p.putBack(c)
	} else {
		p.Discard(c)
	}
	return same
}

// putBack lends c again, or removes it when the pool is closed.
func (p *Pool) putBack(c *Copy) {
	p.mu.Lock()
	if p.closed {
		delete(p.all, c)
		p.mu.Unlock()
		os.RemoveAll(c.Dir)
	} else {
		p.free = append(p.free, c)
		p.mu.Unlock()
	}
	<-p.slots
}

// Discard removes c without looking at it, for a run that was stopped (time
// limit, cancellation) or never started: a process may still have been writing.
// The slot it held is free: a later Acquire makes a fresh copy.
func (p *Pool) Discard(c *Copy) {
	p.mu.Lock()
	delete(p.all, c)
	p.stats.Discards++
	p.mu.Unlock()
	os.RemoveAll(c.Dir)
	<-p.slots
}

// Close removes every copy the pool made and refuses further Acquire calls.
// Copies still borrowed are removed too; their borrowers must be done.
func (p *Pool) Close() error {
	p.mu.Lock()
	p.closed = true
	copies := p.all
	p.all, p.free = make(map[*Copy]struct{}), nil
	p.mu.Unlock()

	var errs []error
	for c := range copies {
		errs = append(errs, os.RemoveAll(c.Dir))
	}
	return errors.Join(errs...)
}

var errPoolClosed = errors.New("sandbox: pool is closed")

// copyTreeFunc is copyTree; tests replace it to hold a copy half way.
var copyTreeFunc = copyTree

// copyTree copies the directory src to dst, which must not exist yet.
func copyTree(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("sandbox: %w", err)
	}
	attempts := [][]string{{"cp", "-R", src, dst}}
	switch runtime.GOOS {
	case "darwin":
		// -c clones with clonefile(2); where that is not possible (not APFS,
		// or another volume) the second attempt is an ordinary copy.
		attempts = [][]string{{"cp", "-cR", src, dst}, {"cp", "-R", src, dst}}
	case "linux":
		attempts = [][]string{{"cp", "-a", "--reflink=auto", src, dst}}
	}

	var out []byte
	var err error
	for _, argv := range attempts {
		os.RemoveAll(dst)
		out, err = exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("sandbox: copy %s: %w: %s", src, err, out)
}
