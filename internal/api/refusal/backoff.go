package refusal

import (
	"context"
	"log/slog"
	"sync"
	"time"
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
// append gives its write back, and the counts of the flush entries go back to
// the limiter with Hold. When the pause ends, one append goes through as a
// probe: it ends the back-off when it works, and starts a longer pause when it
// fails. While the probe runs, no other append goes through.
type backoff struct {
	mu       sync.Mutex
	failures int
	pause    time.Duration
	until    time.Time
	// probing is true while the probe of the end of a pause runs.
	probing bool
}

// failureLog says which line a failed append writes.
type failureLog int

const (
	// logFault writes the line of the failed append.
	logFault failureLog = iota
	// logPause writes the one line of the pause that this failure starts.
	logPause
	// logNone writes no line: a pause is already on, and its line is written.
	logNone
)

// admission is the answer of allow.
type admission int

const (
	// admitNone refuses the append: a pause or its probe is on.
	admitNone admission = iota
	// admitAppend lets the append run.
	admitAppend
	// admitProbe lets the append run as the probe of the end of a pause.
	admitProbe
)

// allow says whether an append may run at now, and whether that append is the
// probe of the end of a pause. Inside a pause, and while the probe runs, it
// refuses the append.
func (b *backoff) allow(now time.Time) admission {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.probing || now.Before(b.until) {
		return admitNone
	}

	if b.failures >= failuresBeforePause {
		b.probing = true

		return admitProbe
	}

	return admitAppend
}

// succeeded ends the back-off after an append that worked.
func (b *backoff) succeeded() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.failures, b.pause, b.until, b.probing = 0, 0, time.Time{}, false
}

// failed counts a failed append at now. probe is true when allow admitted that
// append as the probe. It returns the length of the pause that this failure starts (zero
// when it starts none), the count of failures in a row, and the line to write.
// The failure that reaches failuresBeforePause starts the first pause, and each
// failed probe doubles it up to maxPause. An append that started before the
// pause and fails during it, or during the probe, starts no pause and writes no
// line, so concurrent failures cannot lengthen a pause or write more lines.
func (b *backoff) failed(now time.Time, probe bool) (time.Duration, int, failureLog) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.failures++

	switch {
	case probe && b.probing:
		b.probing = false
	case b.probing || now.Before(b.until):
		return 0, b.failures, logNone
	case b.failures < failuresBeforePause:
		return 0, b.failures, logFault
	default:
		// The failure that reaches failuresBeforePause starts the first pause.
	}

	b.pause = nextPause(b.pause)
	b.until = now.Add(b.pause)

	return b.pause, b.failures, logPause
}

// nextPause returns the pause that follows the pause current.
func nextPause(current time.Duration) time.Duration {
	if current <= 0 {
		return basePause
	}

	return min(current*pauseFactor, maxPause)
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
