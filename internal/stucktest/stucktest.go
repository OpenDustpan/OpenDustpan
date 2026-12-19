// Package stucktest gives the one outer limit of the waits of a store test.
//
// A store test waits for a state change: a backup that ends, a swap that
// waits for a lock, a claim that expires. Each wait ends when the state
// changes. The limit exists only to end a stuck test. It is no deadline for
// the code under test. A test that waits more than one time passes one
// Deadline to each wait, so a stuck test does not wait two times the limit.
package stucktest

import (
	"context"
	"testing"
	"time"
)

// Limit is the time from Start to the end of the last wait of a test. It is
// far above the stall of a loaded machine that runs with the race detector,
// and below the test timeout of a store package.
const Limit = 20 * time.Minute

// Deadline is the one end of the waits of one test.
type Deadline struct {
	tb testing.TB
	at time.Time
}

// Start returns the deadline of the waits of tb: Limit after now.
func Start(tb testing.TB) Deadline {
	tb.Helper()

	return Deadline{tb: tb, at: time.Now().Add(Limit)}
}

// At returns the time at which the waits end.
func (d Deadline) At() time.Time { return d.at }

// Passed reports whether the deadline has passed.
func (d Deadline) Passed() bool { return !time.Now().Before(d.at) }

// Remaining returns the time from now to the deadline. It is zero or more.
func (d Deadline) Remaining() time.Duration { return max(time.Until(d.at), 0) }

// Context returns a child of the context of the test that ends at the
// deadline.
func (d Deadline) Context() (context.Context, context.CancelFunc) {
	return context.WithDeadline(d.tb.Context(), d.at)
}

// Receive returns the next value of ch. It fails the test with what in the
// message when the deadline comes first. It does not watch the context of the
// test: a cleanup runs after that context ends, and a cleanup may wait too.
func Receive[V any](d Deadline, ch <-chan V, what string) V {
	d.tb.Helper()

	timer := time.NewTimer(d.Remaining())
	defer timer.Stop()

	select {
	case v := <-ch:
		return v
	case <-timer.C:
		d.tb.Fatalf("the deadline of the test (%s after its start) passed before %s", Limit, what)
	}

	var zero V

	return zero
}
