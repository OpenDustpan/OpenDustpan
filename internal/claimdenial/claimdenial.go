// Package claimdenial counts the claim give-backs of the runner claimer in the
// shared denial limiter. The claimer (package job) takes the counter as two
// functions, so that the launcher contract, which links package job, does not
// link the limiter.
package claimdenial

import (
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// kind is the kind in the key of the limiter of a give-back.
const kind = "claim-give-back"

// overflowCode is the code of the entry that stands for the give-backs of keys
// that the limiter has no room for.
const overflowCode = "overflow"

// Counter counts give-backs in a denylimit.Limiter. The key of a give-back is
// its job and its code, so the give-backs of one job with different causes
// count apart. The job is the principal of the key: a job has at most three
// codes, so no job reaches the bound of keys for one principal.
type Counter struct {
	limiter *denylimit.Limiter
}

// New returns a Counter with its own limiter. now is the clock of the limiter;
// nil means time.Now. The window is the default window of the limiter.
func New(now func() time.Time) *Counter {
	return &Counter{limiter: denylimit.New(denylimit.Config{
		Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now,
	})}
}

// emitPending calls emit for the count of p.
func emitPending(p denylimit.Pending, emit func(code, job string, count int) bool) {
	if p.Overflow {
		emit(overflowCode, "", p.Suppressed)

		return
	}

	emit(p.Key.Scope, p.Key.Principal, p.Suppressed)
}

// Count records one give-back of job with code. It calls emit for the counts of
// windows that ended, and for this give-back when it opens a window. When emit
// reports a failed append for this give-back, Count gives the write back, so
// the next entry of the key carries its count.
func (c *Counter) Count(code, job string, emit func(code, job string, count int) bool) {
	key := denylimit.Key{Principal: job, Action: kind, Kind: kind, Scope: code}
	d := c.limiter.Allow(key)

	for _, p := range d.Flush {
		emitPending(p, emit)
	}

	if !d.Write {
		return
	}

	entryCode, entryJob := code, job
	if d.Overflow {
		entryCode, entryJob = overflowCode, ""
	}

	if !emit(entryCode, entryJob, d.Suppressed+1) {
		c.limiter.Release(key, d)
	}
}

// Drain calls emit for each count that no entry carries yet, and clears them.
func (c *Counter) Drain(emit func(code, job string, count int) bool) {
	for _, p := range c.limiter.Drain() {
		emitPending(p, emit)
	}
}
