package writebacksvc_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

// share is the number of the deliveries of one connection in one minute.
const share = 5

// spent returns n errors of an adapter whose app has no signed call left.
func spent(n int) []error {
	return slices.Repeat([]error{fmt.Errorf("%w: %w", forge.ErrAppBudget, forge.Unavailable(time.Second, "spent"))}, n)
}

// next runs one phase of a new job of the connection id with the service s, and
// returns the wait of the job, or zero after its delivery.
func (w *delivery) next(s *writebacksvc.Service, id string) time.Duration {
	w.t.Helper()

	n := newDelivery(w.t)
	w.connection, w.job.Spec.Location.Connection = id, id
	w.files, w.heads, w.commits, w.reviews = n.files, n.heads, n.commits, nil
	w.job.Phases[0], w.intent, w.delivered, w.outcome = n.job.Phases[0], nil, nil, nil
	w.postponed, w.calls, w.token = nil, nil, n.token

	if err := s.RunOnce(w.t.Context()); err != nil {
		w.t.Fatalf("RunOnce = %v", err)
	}

	if len(w.postponed) == 1 && w.outcome == nil && len(w.calls) == 0 {
		return w.postponed[0]
	}

	if w.outcome == nil || !w.outcome.Succeeded || len(w.postponed) != 0 {
		w.t.Fatalf("outcome = %+v, waits = %v, calls = %v; want a delivery, or a wait and no call", w.outcome,
			w.postponed, w.calls)
	}

	return 0
}

// TestDeliveriesHaveAShare gives many deliveries of one connection to one
// instance. The ones above the share wait with no call to the Git host, and each
// of them gets a time at which the share is free.
func TestDeliveriesHaveAShare(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	s := w.service()
	start := w.now

	// The uses are 10 seconds apart, so they come free 10 seconds apart too.
	for i := range share {
		if d := w.next(s, "con-1"); d != 0 {
			t.Fatalf("delivery %d waits %s", i, d)
		}

		w.now = w.now.Add(10 * time.Second)
	}

	for i := range 2 * share {
		free := start.Add(time.Duration(i%share)*10*time.Second + time.Duration(1+i/share)*time.Minute)

		if d := w.next(s, "con-1"); d != free.Sub(w.now) {
			t.Fatalf("delivery %d above the share waits %s, want %s", i, d, free.Sub(w.now))
		}
	}

	if d := w.next(s, "con-2"); d != 0 {
		t.Errorf("a delivery of a different connection waits %s", d)
	}

	w.now = start.Add(time.Minute)
	if d := w.next(s, "con-1"); d != 0 {
		t.Errorf("the first delivery after its wait waits %s again", d)
	}

	// The next use comes free 10 seconds later.
	if d := w.next(s, "con-1"); d <= 0 {
		t.Error("a second delivery took a use that is not free")
	}

	for range 20 * share {
		if d := w.next(s, "con-1"); d <= 0 || d > 10*time.Minute {
			t.Fatalf("a delivery far above the share waits %s, want at most 10 minutes", d)
		}
	}
}

// TestDeliverWaitsForTheApp spends the budget of the app before each call in
// turn. The job waits in the queue, keeps its tries and has one commit at the end.
func TestDeliverWaitsForTheApp(t *testing.T) {
	t.Parallel()

	for _, method := range []string{"Open", "ReadFile", "Head", "Commit", "OpenReview"} {
		w := newDelivery(t)
		w.fail[method] = spent(1)

		if method == "Commit" {
			w.fail["FindCommit"] = spent(1)
		}

		if err := w.runOnce(); err != nil {
			t.Fatalf("%s: RunOnce = %v", method, err)
		}

		if !slices.Equal(w.postponed, []time.Duration{time.Minute}) || w.outcome != nil || w.released != 0 ||
			len(w.waits) != 0 {
			t.Errorf("%s: postponed = %v, outcome = %+v, tries again after %v; want one wait in the queue", method,
				w.postponed, w.outcome, w.waits)
		}

		// The intent or the step record alone is enough to find an earlier commit.
		if w.intent != nil && method == "Commit" {
			w.job.Intent = w.intent
		} else if w.intent != nil {
			w.job.Phases[0].Steps = []job.StepRecord{commitBegan(w.now)}
		}

		w.mustDeliver()
	}
}

// commitBegan is the record of a commit step that began at the time at.
func commitBegan(at time.Time) job.StepRecord {
	return job.StepRecord{
		Name: job.WriteBackStepCommit, Token: 1, ExitCode: 0, StartedAt: at, FinishedAt: time.Time{}, Log: nil,
		Earlier: nil, CleanupMode: "", RunAs: nil,
	}
}

// TestDeliverCountsNoWait lets a job wait many times for hours. A failure of the
// server after that is still an early one, and the Git host has its 5 tries.
func TestDeliverCountsNoWait(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.fail["Open"] = spent(20)

	for range 20 {
		if err := w.runOnce(); err != nil {
			t.Fatalf("RunOnce = %v", err)
		}

		w.now = w.now.Add(time.Hour)
	}

	set := maps.Clone(serverErrors())["store"]
	set(w)

	if err := w.runOnce(); err == nil || w.outcome != nil || len(w.postponed) != 20 {
		t.Fatalf("RunOnce = %v, outcome = %+v after %d waits; want a release", err, w.outcome, len(w.postponed))
	}

	w = newDelivery(t)
	w.fail["Open"] = append(spent(1), down(5)...)

	if err := w.runOnce(); err != nil || len(w.postponed) != 1 {
		t.Fatalf("RunOnce = %v with the waits %v", err, w.postponed)
	}

	w.mustFail("did not answer after 5 tries")
}

// TestDeliverWaitAndCancel cancels a job whose commit call found no budget. The
// job ends now and does not wait.
func TestDeliverWaitAndCancel(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.fail["Commit"], w.fail["FindCommit"] = spent(1), spent(1)
	w.after["Commit"] = func() { w.cancel = true }
	w.mustRelease()

	if len(w.postponed) != 0 {
		t.Errorf("postponed = %v, want no wait after a cancel", w.postponed)
	}
}

// TestDeliverPushAfterAWait does not know the result of a push when the budget
// of the app ends. The next claim searches first, and a failure of the search
// says that the result is not known.
func TestDeliverPushAfterAWait(t *testing.T) {
	t.Parallel()

	for _, lands := range []bool{true, false} {
		w := newPush(t)
		w.fail["Commit"], w.fail["FindCommit"] = down(1), spent(1)

		if err := w.runOnce(); err != nil || len(w.postponed) != 1 {
			t.Fatalf("RunOnce = %v with the waits %v, want one wait", err, w.postponed)
		}

		w.job.Intent = w.intent
		w.calls = nil

		if !lands {
			w.fail["FindCommit"] = []error{forge.ErrAuth}
			w.mustFail(unknownPush)

			continue
		}

		w.mustDeliver()

		find, commit := slices.Index(w.calls, "FindCommit"), slices.Index(w.calls, "Commit")
		if find < 0 || commit < find || strings.Contains(w.outcome.Message, "wait") {
			t.Errorf("calls = %v, want a search before the commit", w.calls)
		}
	}
}

// TestDeliverAfterARestore gives the job the row of its first claim, which only
// waited, and keeps the operation with its later claims. One of them made the
// commit, so the run finds it and makes no second one.
func TestDeliverAfterARestore(t *testing.T) {
	t.Parallel()

	for _, delivery := range []job.Delivery{job.DeliveryDirectPush, job.DeliveryReviewRequest} {
		for _, waits := range []int{0, 1} {
			w := newDelivery(t)
			w.job.Spec.Delivery = delivery
			w.mustDeliver()

			first := *w.delivered
			w.job.Intent, w.job.Delivery, w.job.Phases[0].Steps = nil, nil, nil
			w.job.Phases[0].Claims, w.job.Phases[0].Waits = waits, waits
			w.intent, w.delivered, w.outcome = nil, nil, nil
			// The waits of the row, and the claim that made the commit.
			w.token = int64(waits) + 1
			w.mustDeliver()

			if w.delivered == nil || w.writes != 1 || w.delivered.Commit != first.Commit {
				t.Errorf(
					"%s, %d waits: %d writes, delivery %+v; want 1 and %+v",
					delivery,
					waits,
					w.writes,
					w.delivered,
					first,
				)
			}
		}
	}
}

// TestDeliverUnknownAfterARestore cannot search for the push of a claim that the
// restored row does not have. The job says that its commit can be on the branch.
func TestDeliverUnknownAfterARestore(t *testing.T) {
	t.Parallel()

	for _, call := range []string{"Open", "FindCommit"} {
		for _, lost := range []bool{false, true} {
			w := newPush(t)
			w.job.Phases[0].Claims, w.job.Phases[0].Waits, w.token = 1, 1, 1
			w.fail[call] = []error{forge.ErrAuth}

			if lost {
				w.token++
				w.mustFail(unknownPush)

				continue
			}

			if err := w.runOnce(); err != nil || w.outcome == nil || strings.Contains(w.outcome.Message, unknownPush) {
				t.Errorf("%s, no missing claim: RunOnce = %v, outcome = %+v; want no doubt", call, err, w.outcome)
			}
		}
	}
}

// TestDeliverUntrustedBeforeAWait finds a commit that is not from the server and
// then no budget. The security failure must not wait.
func TestDeliverUntrustedBeforeAWait(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Phases[0].Claims = 1
	w.job.Phases[0].Steps = []job.StepRecord{commitBegan(w.now)}
	w.fail["FindCommit"] = []error{forge.ErrNotFound, forge.ErrUntrustedCommit}
	w.fail["Head"] = spent(1)
	w.mustFail("was not made by the Git host connection")

	if len(w.postponed) != 0 {
		t.Errorf("postponed = %v, want no wait", w.postponed)
	}
}
