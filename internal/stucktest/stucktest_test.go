package stucktest_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stucktest"
)

// TestStartEndsAtTheLimit checks that the deadline is Limit after Start, and
// that its context ends at it.
func TestStartEndsAtTheLimit(t *testing.T) {
	t.Parallel()

	before := time.Now()
	d := stucktest.Start(t)

	if got := d.At().Sub(before); got < stucktest.Limit || got > stucktest.Limit+time.Minute {
		t.Fatalf("deadline is %s after the start, want about %s", got, stucktest.Limit)
	}

	if r := d.Remaining(); r <= 0 || r > stucktest.Limit {
		t.Fatalf("Remaining = %s, want above 0 and at most %s", r, stucktest.Limit)
	}

	if d.Passed() {
		t.Fatal("Passed = true at the start, want false")
	}

	ctx, cancel := d.Context()
	defer cancel()

	if at, ok := ctx.Deadline(); !ok || !at.Equal(d.At()) {
		t.Fatalf("context deadline = %v, %v; want %v", at, ok, d.At())
	}
}

// TestReceiveReturnsTheValue checks that Receive returns a value that is
// ready.
func TestReceiveReturnsTheValue(t *testing.T) {
	t.Parallel()

	ch := make(chan int, 1)
	ch <- 7

	if got := stucktest.Receive(stucktest.Start(t), ch, "the value"); got != 7 {
		t.Fatalf("Receive = %d, want 7", got)
	}
}
