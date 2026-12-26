// Package claimdenial counts the claim give-backs of the runner claimer in a
// denial limiter of its own, with the window and the bounds of the shared one.
// Its keys are not refusal keys, so they do not go into the limiter of the
// refusal recorder, whose flush writes entries of another shape. The server
// keeps one Counter and drains it at shutdown. The claimer (package job) takes the counter as two
// functions, so that the launcher contract, which links package job, does not
// link the limiter.
package claimdenial

import (
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
)

// kind is the kind in the key of the limiter of a give-back.
const kind = "claim-give-back"

// overflowCode is the code of the entry that stands for the give-backs of keys
// that the limiter has no room for.
const overflowCode = "overflow"

// Counter counts give-backs in a denylimit.Limiter. The key of a give-back is
// its job and its code (the Action of the key), so the give-backs of one job with different causes
// count apart. The job is the principal of the key: a job has at most three
// codes, so no job reaches the bound of keys for one principal.
type Counter struct {
	limiter *denylimit.Limiter

	// mu guards held and heldOverflow.
	mu sync.Mutex
	// held holds the counts of ended windows whose entry failed to append. The
	// next Count writes them first. It never holds more than
	// denylimit.DefaultMaxKeys items.
	held []denylimit.Pending
	// heldOverflow counts the give-backs of the items that did not fit in held.
	heldOverflow int
}

// New returns a Counter with its own limiter. now is the clock of the limiter;
// nil means time.Now. The window is the default window of the limiter.
func New(now func() time.Time) *Counter {
	return &Counter{
		limiter: denylimit.New(denylimit.Config{
			Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now,
		}),
		mu:           sync.Mutex{},
		held:         nil,
		heldOverflow: 0,
	}
}

// emitPending calls emit for the count of p, and reports whether the append
// worked.
func emitPending(p denylimit.Pending, emit func(code, job string, count int) bool) bool {
	if p.Overflow {
		return emit(overflowCode, "", p.Suppressed)
	}

	return emit(p.Key.Action, p.Key.Principal, p.Suppressed)
}

// Count records one give-back of job with code. It calls emit for the counts of
// windows that ended, and for this give-back when it opens a window. When emit
// reports a failed append for this give-back, Count gives the write back, so
// the next entry of the key carries its count.
func (c *Counter) Count(code, job string, emit func(code, job string, count int) bool) {
	key := denylimit.Key{Principal: job, Action: code, Kind: kind, Scope: audit.ServerScope}
	d := c.limiter.Allow(key)

	// The counts that an earlier failed append held go out first.
	c.emitAll(append(c.takeHeld(), d.Flush...), emit)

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
// A count whose append fails stays held for a later Count or Drain.
func (c *Counter) Drain(emit func(code, job string, count int) bool) {
	c.emitAll(append(c.takeHeld(), c.limiter.Drain()...), emit)
}

// emitAll calls emit for each count of pending. It stops at the first append
// that fails and holds that count and the rest, so a failed append never loses
// a count. The next Count or Drain writes them.
func (c *Counter) emitAll(pending []denylimit.Pending, emit func(code, job string, count int) bool) {
	for i := range pending {
		if !emitPending(pending[i], emit) {
			c.hold(pending[i:])

			return
		}
	}
}

// hold keeps the counts of pending for a later write. A count that does not fit
// in the bound joins heldOverflow, so no count is lost.
func (c *Counter) hold(pending []denylimit.Pending) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for i := range pending {
		p := &pending[i]
		switch {
		case p.Suppressed <= 0:
			continue
		case p.Overflow, len(c.held) >= denylimit.DefaultMaxKeys:
			c.heldOverflow += p.Suppressed
		default:
			c.held = append(c.held, *p)
		}
	}
}

// takeHeld returns the held counts and clears them.
func (c *Counter) takeHeld() []denylimit.Pending {
	c.mu.Lock()
	defer c.mu.Unlock()

	out := c.held
	if c.heldOverflow > 0 {
		out = append(out, denylimit.Pending{
			Key:        denylimit.Key{Principal: "", Action: "", Kind: "", Scope: ""},
			Suppressed: c.heldOverflow, Overflow: true, Network: "", First: "",
		})
	}

	c.held, c.heldOverflow = nil, 0

	return out
}
