package client

import (
	"context"
	"log/slog"
	"testing"
)

// TestBeforePollAfterADrain checks a drain that comes between the check of the loop
// and the call of BeforePoll: there is no context to end, so the call does not start.
func TestBeforePollAfterADrain(t *testing.T) {
	t.Parallel()

	var l Loop

	l.log = slog.New(slog.DiscardHandler)
	l.cfg.BeforePoll = func(context.Context) error {
		t.Error("the check ran after the drain")

		return nil
	}

	l.Drain()

	failures := 0
	if ready, err := l.beforePoll(t.Context(), &failures); ready || err != nil {
		t.Fatalf("beforePoll = %t, %v; want not ready and no error", ready, err)
	}
}
