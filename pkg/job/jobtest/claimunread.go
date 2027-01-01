package jobtest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// unreadGate is a guard that cannot read the gates of one unit.
type unreadGate struct{ unit identity.Object }

func (unreadGate) MissingParts() error { return nil }

func (g unreadGate) Enforced(_ context.Context, unit identity.Object) ([]job.EnforcedGate, error) {
	if unit == g.unit {
		return nil, errGateStoreLines
	}

	return nil, nil
}

// unreadCase is a dispatched job whose gates cannot be read.
type unreadCase struct {
	h Harness
	f fixture
	j job.Job
}

func newUnreadCase(t *testing.T, h Harness) unreadCase {
	t.Helper()

	f := setUp(t, h)

	return unreadCase{
		h: h,
		f: f,
		j: dispatched(t, h, f, plannedJob{unit: unitName(0), op: job.OperationRefresh, steps: changeSteps()}),
	}
}

// poll polls once with the given claimer clock.
func (u *unreadCase) poll(t *testing.T, now func() time.Time) (job.Assignment, error) {
	t.Helper()

	c := job.NewClaimer(u.h.Jobs, u.h.Durable, u.h.Namespaces, unreadGate{unit: u.j.Spec.Unit},
		job.WithClaimerClock(now))

	return c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&u.j)))
}

// pollAfterWait polls until the wait of the job ended and the claimer met it again.
func (u *unreadCase) pollAfterWait(t *testing.T, now func() time.Time) {
	t.Helper()

	end := time.After(claimWait)

	for {
		a, err := u.poll(t, now)
		if a.Job.ID != "" {
			t.Fatalf("the poll claimed the job %s, whose gates cannot be read", a.Job.ID)
		}

		if !errors.Is(err, durable.ErrNoWork) {
			return
		}

		select {
		case <-end:
			t.Fatalf("no poll met the job again within %s", claimWait)
		case <-time.After(pollEvery):
		}
	}
}

// check checks that the job waits for want, with its reason and one audit entry.
func (u *unreadCase) check(t *testing.T, want func(time.Duration) bool) {
	t.Helper()

	got := jobOf(t, u.h, u.j.ID)
	if p := &got.Phases[0]; got.State != job.StateDispatched || got.Wait != job.WaitGatesUnread || p.Claims != 0 ||
		p.Waits != 0 || len(p.Refusals) != 0 || !got.StateChangedAt.Equal(u.j.StateChangedAt) {
		t.Fatalf(
			"job = %s, wait %q, %d claims, %d waits, %d refusals, state since %s; "+
				"want dispatched since %s, %q, and no count",
			got.State,
			got.Wait,
			p.Claims,
			p.Waits,
			len(p.Refusals),
			got.StateChangedAt,
			u.j.StateChangedAt,
			job.WaitGatesUnread,
		)
	}

	op, err := u.h.Durable.Get(t.Context(), durable.ID(got.Phases[0].Operation))
	if err != nil || op.State != durable.StatePending || !want(op.NotBefore.Sub(op.UpdatedAt)) {
		t.Fatalf("operation = %s, a wait of %s, %v", op.State, op.NotBefore.Sub(op.UpdatedAt), err)
	}

	u.checkEntry(t)
}

// checkEntry checks that the polls wrote one entry for the job.
func (u *unreadCase) checkEntry(t *testing.T) {
	t.Helper()

	n := 0

	entries := claimEntriesOf(t, u.h, u.f)
	for i := range entries {
		e := &entries[i]
		if e.JobID != string(u.j.ID) {
			continue
		}

		n++

		if e.Outcome != audit.OutcomeDenied ||
			e.Reason != "the claim is refused: the gates of the unit cannot be read" {
			t.Errorf("audit entry = %s, %q; want denied with the reason", e.Outcome, e.Reason)
		}
	}

	if n != 1 {
		t.Fatalf("%d runner:claim entries of the job, want one for the start of the wait", n)
	}
}

// testClaimUnreadWaits proves that a job whose gates cannot be read waits longer
// after each poll, up to one minute, and that a person can see the reason. Its
// claims do not count, and its dispatch timeout goes on.
func testClaimUnreadWaits(t *testing.T, h Harness) {
	t.Helper()

	u := newUnreadCase(t, h)

	if _, err := u.poll(t, time.Now); err == nil || errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim = %v, want the read error", err)
	}

	u.check(t, func(d time.Duration) bool { return d == time.Second })

	if _, err := u.poll(t, time.Now); !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim before the wait ended = %v, want durable.ErrNoWork", err)
	}

	// The operation store decides when the next poll can claim the job.
	// Its clock can have less precision than the job timestamp. Measure
	// the backoff from exactly one second after the recorded hold.
	at := jobOf(t, h, u.j.ID).UpdatedAt.Add(time.Second)
	u.pollAfterWait(t, func() time.Time { return at })
	u.check(t, func(d time.Duration) bool { return d == 2*time.Second })

	if got := cancelJob(t, h, u.f, u.j.ID); got.State != job.StateCanceled || got.Wait != job.WaitNone {
		t.Fatalf("cancel of a job that waits = %s, wait %q; want canceled", got.State, got.Wait)
	}
}

// testClaimUnreadLimits proves the two limits of the wait: a clock that is far
// ahead, or behind, does not make it longer than one minute or shorter than one
// second.
func testClaimUnreadLimits(t *testing.T, h Harness) {
	t.Helper()

	u := newUnreadCase(t, h)

	for _, tc := range []struct{ ahead, want time.Duration }{
		{0, time.Second}, {-time.Hour, time.Second}, {time.Hour, time.Minute},
	} {
		u.pollAfterWait(t, func() time.Time { return time.Now().Add(tc.ahead) })
		u.check(t, func(d time.Duration) bool { return d == tc.want })
	}
}

// testClaimUnreadOthers proves that a job behind the one that waits runs.
func testClaimUnreadOthers(t *testing.T, h Harness) {
	t.Helper()

	u := newUnreadCase(t, h)
	other := dispatched(t, h, u.f, plannedJob{unit: unitName(1), op: job.OperationRefresh, steps: changeSteps()})

	if a, err := u.poll(t, time.Now); err != nil || a.Job.ID != other.ID {
		t.Fatalf("Claim = %s, %v; want the job %s behind the unread one", a.Job.ID, err, other.ID)
	}

	u.check(t, func(d time.Duration) bool { return d == time.Second })

	// The guard of the harness reads the gates, so the job runs after its wait.
	a, err := claimAgain(t, h, runnerTwo, runnerKind(&u.j))
	if err != nil || a.Job.ID != u.j.ID || a.Job.Wait != job.WaitNone || a.Job.Phases[0].Claims != 1 {
		t.Fatalf("Claim after the guard recovers = %s, wait %q, %v; want job %s", a.Job.ID, a.Job.Wait, err, u.j.ID)
	}
}

// testClaimUnreadTakeover proves that a job that ran before its holder was lost
// keeps its state: its steps can have changed resources, so it is not a job that no
// executor ran.
func testClaimUnreadTakeover(t *testing.T, h Harness) {
	t.Helper()

	u := newUnreadCase(t, h)
	a := claim(t, h, runnerOne, longRenew, runnerKind(&u.j))
	lapse(t, h, &a)
	u.pollAfterWait(t, time.Now)

	got, op := jobOf(t, h, u.j.ID), opState(t, h, a.Claim)
	if got.State != job.StateRunning || got.Wait != job.WaitNone || op.State != durable.StatePending ||
		op.NotBefore.After(op.UpdatedAt) {
		t.Fatalf("job = %s, wait %q, operation %s not before %s; want running with no wait", got.State, got.Wait,
			op.State, op.NotBefore)
	}
}

// testClaimUnreadKeepsRefusal proves that a wait for the gates does not give the phase
// back to the runner that refused it.
func testClaimUnreadKeepsRefusal(t *testing.T, h Harness) {
	t.Helper()

	h = withOthers(t, h, &fixedOthers{found: true, err: nil, mu: sync.Mutex{}, refused: nil})
	u := newUnreadCase(t, h)
	refuse(t, h, &u.j, runnerOne, job.ReleaseImagePullFailed)

	c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, unreadGate{unit: u.j.Spec.Unit})
	if _, err := c.Claim(t.Context(), request(runnerTwo, longRenew, runnerKind(&u.j))); err == nil ||
		errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim = %v, want the read error", err)
	}

	pause(t, time.Second+pollEvery)
	noWork(t, h, runnerOne, runnerKind(&u.j), "of a phase that it refused, after a wait for the gates")
	claim(t, h, runnerTwo, longRenew, runnerKind(&u.j))
}
