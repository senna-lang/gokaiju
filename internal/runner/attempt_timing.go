//go:build darwin || linux

package runner

import (
	"sync/atomic"
	"time"
)

// AttemptStat is how many times one kind of attempt ran and the sum of the
// monotonic time spent inside those runs, sandbox included.
type AttemptStat struct {
	Runs int64
	Work time.Duration
}

// attemptKind selects a bucket on AttemptRecorder. It is not part of the
// public contract: callers inside this package pass it to attempt.
type attemptKind int

const (
	kindFirst attemptKind = iota
	kindConfirm
	kindRetry
	kindCheck
	kindFallback
)

// AttemptRecorder counts attempts for one package. A nil recorder is off:
// attempt does not read the clock and does not allocate for accounting.
// It is safe for concurrent Test and holds calls.
type AttemptRecorder struct {
	first    attemptCounter
	confirm  attemptCounter
	retry    attemptCounter
	check    attemptCounter
	fallback attemptCounter
}

type attemptCounter struct {
	runs atomic.Int64
	work atomic.Int64
}

func (c *attemptCounter) add(d time.Duration) {
	c.runs.Add(1)
	c.work.Add(int64(d))
}

func (c *attemptCounter) stat() AttemptStat {
	return AttemptStat{Runs: c.runs.Load(), Work: time.Duration(c.work.Load())}
}

func (r *AttemptRecorder) add(kind attemptKind, d time.Duration) {
	if r == nil {
		return
	}
	switch kind {
	case kindFirst:
		r.first.add(d)
	case kindConfirm:
		r.confirm.add(d)
	case kindRetry:
		r.retry.add(d)
	case kindCheck:
		r.check.add(d)
	default:
		r.fallback.add(d)
	}
}

// AddFallback records one fallback compilation, including a build that
// returns nonviable. d is the time spent in that build only.
func (r *AttemptRecorder) AddFallback(d time.Duration) {
	r.add(kindFallback, d)
}

// First is the first mutant test process of a decision (narrowed or direct full).
func (r *AttemptRecorder) First() AttemptStat { return r.first.stat() }

// Confirm is a confirmation after a passing first attempt, including a direct
// full-suite confirmation when no narrowed confirmation set is available.
func (r *AttemptRecorder) Confirm() AttemptStat { return r.confirm.stat() }

// Retry is a full-suite run after a subset failed and the unmutated subset
// check could not validate it.
func (r *AttemptRecorder) Retry() AttemptStat { return r.retry.stat() }

// Check is an unmutated subset subprocess that Profile.holds actually started.
func (r *AttemptRecorder) Check() AttemptStat { return r.check.stat() }

// Fallback is fallback compilations recorded with AddFallback.
func (r *AttemptRecorder) Fallback() AttemptStat { return r.fallback.stat() }
