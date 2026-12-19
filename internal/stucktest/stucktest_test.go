package stucktest_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/stucktest"
)

// TestStartEndsAtTheLimit checks that the deadline is at most Limit away
// after Start, and that its context ends at it.
func TestStartEndsAtTheLimit(t *testing.T) {
	t.Parallel()

	d := stucktest.Start(t)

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
