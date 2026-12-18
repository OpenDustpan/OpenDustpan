package refusal

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// The bounds of the back-off of a Recorder whose audit store keeps failing.
const (
	// failuresBeforePause is the number of consecutive failed appends after which
	// the Recorder pauses all its appends. Three failures in a row show that the
	// store is down and not that one entry was bad.
	failuresBeforePause = 3
	// basePause is the first pause. Each later pause without a successful append
	// between them is twice as long as the one before it.
	basePause = time.Second
	// maxPause is the longest pause. It is well below the one-minute window of
	// the limiter, so a refusal that waits for the pause waits for less than
	// the limiter already allows.
	maxPause = 15 * time.Second
	// pauseFactor is the growth of the pause after a failed probe.
	pauseFactor = 2
)

// backoff is the state of the pause of one Recorder. After failuresBeforePause
// consecutive failed appends it refuses every append for a pause that grows
// twofold up to maxPause. The limiter still counts each refusal: a refused
// append gives its write back, and the counts of the flush entries wait in held
// until an append works. When the pause ends, one append goes through as a
// probe: it ends the back-off when it works, and starts a longer pause when it
// fails.
type backoff struct {
	mu       sync.Mutex
	failures int
	pause    time.Duration
	until    time.Time
	// held holds the counts of earlier windows whose entries no append could
	// write yet. It never holds more than denylimit.DefaultMaxKeys items.
	held []denylimit.Pending
	// heldOverflow counts refusals of items that did not fit in held.
	heldOverflow int
}

// allow reports whether an append may run at now. Inside a pause it reports
// false. At the end of a pause it reports true for one caller, the probe, and
// holds the other callers back for the same pause until the probe answers.
func (b *backoff) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	if now.Before(b.until) {
		return false
	}

	if b.failures >= failuresBeforePause {
		b.until = now.Add(b.pause)
	}

	return true
}

// succeeded ends the back-off after an append that worked.
func (b *backoff) succeeded() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.failures, b.pause, b.until = 0, 0, time.Time{}
}

// failed counts a failed append at now. It returns the length of the pause that
// this failure starts, or zero when the failure starts no pause. The failure
// that reaches failuresBeforePause starts the first pause, and each later one
// doubles it up to maxPause.
func (b *backoff) failed(now time.Time) (time.Duration, int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.failures++
	if b.failures < failuresBeforePause {
		return 0, b.failures
	}

	b.pause = nextPause(b.pause)
	b.until = now.Add(b.pause)

	return b.pause, b.failures
}

// nextPause returns the pause that follows the pause current.
func nextPause(current time.Duration) time.Duration {
	if current <= 0 {
		return basePause
	}

	return min(current*pauseFactor, maxPause)
}

// hold keeps the counts of pending until an append works. A count that does not
// fit in the bound joins heldOverflow, so no count is lost.
func (b *backoff) hold(pending []denylimit.Pending) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for _, p := range pending {
		switch {
		case p.Overflow:
			b.heldOverflow += p.Suppressed
		case len(b.held) < denylimit.DefaultMaxKeys:
			b.held = append(b.held, p)
		default:
			b.heldOverflow += p.Suppressed
		}
	}
}

// take returns the held counts, with pending after them, and clears them.
func (b *backoff) take(pending []denylimit.Pending) []denylimit.Pending {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.held) == 0 && b.heldOverflow == 0 {
		return pending
	}

	out := make([]denylimit.Pending, 0, len(b.held)+len(pending)+1)
	out = append(out, b.held...)
	out = append(out, pending...)
	if b.heldOverflow > 0 {
		out = append(out, denylimit.Pending{
			Key: denylimit.Key{Principal: "", Action: "", Kind: "", Scope: ""}, Suppressed: b.heldOverflow,
			Overflow: true, Network: "", First: "",
		})
	}

	b.held, b.heldOverflow = nil, 0

	return out
}

// logPause writes the one line of a pause. It holds the length of the pause and
// the count of failures only, never the text of an error.
func (r *Recorder) logPause(ctx context.Context, pause time.Duration, failures int) {
	if r.logger == nil {
		return
	}

	r.logger.WarnContext(ctx, "audit appends of refused requests paused: the audit store keeps failing",
		slog.Duration("pause", pause), slog.Int("consecutive_failures", failures))
}
