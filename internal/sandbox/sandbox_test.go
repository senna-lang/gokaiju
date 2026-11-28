//go:build darwin || linux

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// module makes a small module directory: a file, a nested file, a hidden
// directory (like .git) and a symbolic link.
func module(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, content string) {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n")
	write("sub/a.go", "package sub\n")
	write(".git/HEAD", "ref: refs/heads/main\n")
	if err := os.Symlink("sub/a.go", filepath.Join(dir, "link.go")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newPool(t *testing.T, src string, max int) *Pool {
	t.Helper()
	p := NewPool(src, filepath.Join(t.TempDir(), "sandboxes"), max)
	t.Cleanup(func() { p.Close() })
	return p
}

func TestCopyHoldsTheWholeModule(t *testing.T) {
	src := module(t)
	c, err := newPool(t, src, 1).Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"go.mod", "sub/a.go", ".git/HEAD"} {
		want, _ := os.ReadFile(filepath.Join(src, rel))
		got, err := os.ReadFile(filepath.Join(c.Dir, rel))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s: got %q, %v; want %q", rel, got, err, want)
		}
	}
	target, err := os.Readlink(filepath.Join(c.Dir, "link.go"))
	if err != nil || target != "sub/a.go" {
		t.Errorf("symlink: target %q, %v; want it kept as sub/a.go", target, err)
	}
}

func TestCopyIsIndependentOfTheSource(t *testing.T) {
	src := module(t)
	c, err := newPool(t, src, 1).Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Dir, "sub", "a.go"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Dir, "new.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(src, "sub", "a.go"))
	if string(got) != "package sub\n" {
		t.Errorf("the source changed through the copy: %q", got)
	}
	if _, err := os.Stat(filepath.Join(src, "new.txt")); err == nil {
		t.Error("a file made in the copy appeared in the source")
	}
}

func TestReturnedCopyIsReused(t *testing.T) {
	p := newPool(t, module(t), 2)
	a, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p.Return(a)
	b, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a.Dir != b.Dir {
		t.Errorf("a released copy was not reused: %s then %s", a.Dir, b.Dir)
	}
}

func TestCopiesAreCreatedWhenNeededAndAreDistinct(t *testing.T) {
	p := newPool(t, module(t), 3)
	seen := map[string]bool{}
	for range 3 {
		c, err := p.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if seen[c.Dir] {
			t.Fatalf("two borrowers got %s", c.Dir)
		}
		seen[c.Dir] = true
	}
	entries, _ := os.ReadDir(p.root)
	if len(entries) != 3 {
		t.Errorf("%d copies on disk, want 3", len(entries))
	}
}

func TestAcquireWaitsAtTheLimitAndGivesUpWithTheContext(t *testing.T) {
	p := newPool(t, module(t), 1)
	held, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Acquire(ctx); err == nil || ctx.Err() == nil {
		t.Fatalf("Acquire at the limit returned %v, want it to wait until ctx ended", err)
	}

	got := make(chan *Copy)
	go func() {
		c, _ := p.Acquire(context.Background())
		got <- c
	}()
	select {
	case <-got:
		t.Fatal("Acquire returned while the only copy was borrowed")
	case <-time.After(50 * time.Millisecond):
	}
	p.Return(held)
	select {
	case c := <-got:
		if c == nil || c.Dir != held.Dir {
			t.Errorf("waiting Acquire got %v, want the released copy", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not wake up after Return")
	}
}

func TestDiscardedCopyIsRemovedAndReplaced(t *testing.T) {
	p := newPool(t, module(t), 1)
	a, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "debris.tmp"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p.Discard(a)
	if _, err := os.Stat(a.Dir); !os.IsNotExist(err) {
		t.Errorf("discarded copy still exists (stat error: %v)", err)
	}

	b, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire after Discard: %v (the slot must be free again)", err)
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "debris.tmp")); err == nil {
		t.Error("the replacement copy carries the debris of the discarded one")
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "go.mod")); err != nil {
		t.Errorf("replacement copy is incomplete: %v", err)
	}
}

func TestLimitHoldsUnderConcurrency(t *testing.T) {
	const limit = 3
	p := newPool(t, module(t), limit)
	var (
		mu          sync.Mutex
		inUse, peak int
		wg          sync.WaitGroup
	)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := p.Acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			inUse++
			peak = max(peak, inUse)
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			inUse--
			mu.Unlock()
			p.Return(c)
		}()
	}
	wg.Wait()
	if peak > limit {
		t.Errorf("%d copies borrowed at once, limit %d", peak, limit)
	}
	if entries, _ := os.ReadDir(p.root); len(entries) > limit {
		t.Errorf("%d copies created, limit %d", len(entries), limit)
	}
}

func TestCloseRemovesEveryCopy(t *testing.T) {
	p := newPool(t, module(t), 2)
	a, _ := p.Acquire(context.Background())
	b, _ := p.Acquire(context.Background())
	p.Return(a)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Copy{a, b} {
		if _, err := os.Stat(c.Dir); !os.IsNotExist(err) {
			t.Errorf("%s survives Close (stat error: %v)", c.Dir, err)
		}
	}
	if _, err := p.Acquire(context.Background()); err == nil {
		t.Error("Acquire after Close succeeded")
	}
}

func TestFailedCopyIsAnErrorAndFreesTheSlot(t *testing.T) {
	p := newPool(t, filepath.Join(t.TempDir(), "missing"), 1)
	for range 2 {
		if _, err := p.Acquire(context.Background()); err == nil {
			t.Fatal("copying a missing module succeeded")
		}
	}
}

// A copy that is still being made when the pool is closed must not outlive
// the pool: Close cannot see it yet, so Acquire has to remove it itself.
func TestCloseDuringCopyRemovesTheCopy(t *testing.T) {
	made := make(chan string, 1)
	proceed := make(chan struct{})
	real := copyTreeFunc
	copyTreeFunc = func(ctx context.Context, src, dst string) error {
		if err := real(ctx, src, dst); err != nil {
			return err
		}
		made <- dst
		<-proceed
		return nil
	}
	t.Cleanup(func() { copyTreeFunc = real })

	p := newPool(t, module(t), 1)
	errc := make(chan error, 1)
	go func() {
		_, err := p.Acquire(context.Background())
		errc <- err
	}()
	dst := <-made
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	close(proceed)

	if err := <-errc; err == nil {
		t.Error("Acquire returned a copy of a pool that was closed meanwhile")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("the copy made while Close ran survives (stat error: %v)", err)
	}
}

func TestStatsCountCopiesAndTheirTime(t *testing.T) {
	p := newPool(t, module(t), 2)
	a, _ := p.Acquire(context.Background())
	b, _ := p.Acquire(context.Background())
	p.Return(a)
	p.Discard(b)
	c, _ := p.Acquire(context.Background()) // reuses a
	p.Return(c)
	d, _ := p.Acquire(context.Background()) // a again
	e, _ := p.Acquire(context.Background()) // a new one: b was discarded
	p.Return(d)
	p.Return(e)
	if st := p.Stats(); st.Copies != 3 || st.CopyTime <= 0 {
		t.Errorf("Stats = %+v; want 3 copies and some time", st)
	}
}

// Return lends the copy again only if its tree is exactly as it was when it
// was made, whatever the run's outcome was.
func TestReturnLendsAnUnchangedCopyAgain(t *testing.T) {
	p := newPool(t, module(t), 1)
	ctx := context.Background()

	a, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Made and removed again: nothing is left.
	if err := os.WriteFile(filepath.Join(a.Dir, "sub", "tmp.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(a.Dir, "sub", "tmp.txt")); err != nil {
		t.Fatal(err)
	}
	p.Return(a)
	b, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.Dir != b.Dir {
		t.Errorf("an unchanged copy was not reused: %s then %s", a.Dir, b.Dir)
	}

	if err := os.WriteFile(filepath.Join(b.Dir, "debris.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p.Return(b)
	if _, err := os.Stat(b.Dir); !os.IsNotExist(err) {
		t.Errorf("a changed copy still exists (stat error: %v)", err)
	}
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, "debris.txt")); err == nil {
		t.Error("the replacement carries the debris")
	}
	st := p.Stats()
	if st.Copies != 2 || st.Compares != 2 || st.Discards != 1 {
		t.Errorf("Stats = %+v, want 2 copies, 2 comparisons, 1 discard", st)
	}
}

// The reference is the tree as it was made: a file a returned copy has kept is
// not accepted later as the new normal.
func TestReturnDoesNotMakeALeftoverTheNewReference(t *testing.T) {
	p := newPool(t, module(t), 1)
	a, _ := p.Acquire(context.Background())
	if err := os.WriteFile(filepath.Join(a.Dir, "kept.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p.Return(a) // discarded
	b, _ := p.Acquire(context.Background())
	p.Return(b) // untouched: kept
	c, _ := p.Acquire(context.Background())
	if _, err := os.Stat(filepath.Join(c.Dir, "kept.txt")); err == nil {
		t.Error("kept.txt survived into a lent copy")
	}
	if st := p.Stats(); st.Copies != 2 {
		t.Errorf("Copies = %d, want 2", st.Copies)
	}
}

// A copy that cannot be walked any more is not trusted.
func TestReturnDiscardsACopyThatCannotBeRead(t *testing.T) {
	p := newPool(t, module(t), 1)
	a, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.Dir); err != nil {
		t.Fatal(err)
	}
	p.Return(a)
	if st := p.Stats(); st.Discards != 1 {
		t.Errorf("Stats = %+v, want the copy discarded", st)
	}
	if _, err := p.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire after the discard: %v (the slot must be free)", err)
	}
}
