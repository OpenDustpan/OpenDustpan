package writebacksvc

import (
	"fmt"
	"testing"
	"time"
)

// TestBudgetForgetsIdleConnections uses many connections one time. The memory of
// the budget must not grow with each connection that ever had a use.
func TestBudgetForgetsIdleConnections(t *testing.T) {
	t.Parallel()

	b, now := newBudget(1, errBusy), time.Unix(0, 0)

	for i := range 100 {
		key := fmt.Sprintf("acme/%d", i)
		b.turn(key, now)
		b.turn(key, now)
	}

	b.turn("acme/last", now.Add(2*window))

	if len(b.used) != 1 {
		t.Errorf("the budget holds %d connections, want only the last one", len(b.used))
	}
}

// TestBudgetBooksNoTurnAtTheLongestWait asks again and again with a full budget.
// A caller with the longest wait asks again later, so it must not take a turn.
func TestBudgetBooksNoTurnAtTheLongestWait(t *testing.T) {
	t.Parallel()

	const key = "acme/con-1"

	b, now := newBudget(1, errBusy), time.Unix(0, 0)

	for range 100 {
		b.turn(key, now)
	}

	if d := b.turn(key, now); d != maxTurnWait {
		t.Errorf("wait = %s, want %s", d, maxTurnWait)
	}

	if got, want := len(b.used[key].turns), int(maxTurnWait/window); got != want {
		t.Errorf("the budget holds %d turns, want %d", got, want)
	}
}
