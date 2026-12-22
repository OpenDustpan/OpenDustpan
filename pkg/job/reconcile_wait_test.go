package job_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errHoldWrite is the error of a write of a wait that fails.
var errHoldWrite = errors.New("the write failed")

// refusingStore is a store that refuses each dispatch with refusal.
type refusingStore struct {
	freezingStore

	refusal error
}

// Apply implements job.Store.
func (s refusingStore) Apply(context.Context, job.Change, namespace.Fence, []audit.Entry) (job.Job, error) {
	return job.Job{}, s.refusal
}

// waitPass runs one reconcile of a queued job that shows the wait shown, over a
// store that refuses the dispatch with refusal.
func waitPass(t *testing.T, shown job.WaitHold, refusal, holdErr error) *queuedStore {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	s := new(queuedStore)
	s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
	s.queued.Wait, s.queued.WaitsFor = shown.Reason, shown.For
	s.holdErr = holdErr

	r, err := job.NewReconciler(reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store = refusingStore{freezingStore: defaultsFixture(s), refusal: refusal}
		c.Namespaces = acmeNamespaces{}
		c.Recheck = noDefaults
		c.Now = freezeTestNow
	}))
	if err != nil {
		t.Fatal(err)
	}

	if res, err := r.Reconcile(t.Context()); err != nil || res != reconcileResult(0, 1) {
		t.Fatalf("Reconcile = %+v, %v; want one waiting job", res, err)
	}

	return s
}

// checkHolds fails t unless the reconcile wrote the waits want, each with a denied
// entry that holds no text of the error.
func checkHolds(t *testing.T, s *queuedStore, want []job.WaitHold) {
	t.Helper()

	if len(s.holds) != len(want) || len(s.held) != len(want) || len(s.denied) != 0 {
		t.Fatalf("holds = %+v with %d entries and %d denials, want %+v", s.holds, len(s.held), len(s.denied),
			want)
	}

	for i := range want {
		if s.holds[i] != want[i] {
			t.Fatalf("hold = %+v, want %+v", s.holds[i], want[i])
		}

		e := s.held[i]
		if e.Outcome != audit.OutcomeDenied || !strings.Contains(e.Reason, string(job.WaitUnitBusy)) ||
			strings.Contains(e.Reason, "\n") || strings.Contains(e.Reason, "second line") {
			t.Fatalf("entry = %s, %q; want a denied entry with the wait reason and no text of the error",
				e.Outcome, e.Reason)
		}
	}
}

// TestReconcileShowsTheWait checks which wait the reconcile writes after a refused
// dispatch. It writes only when the reason or the holder changes, and a refusal
// that names no holder never puts its text into the job or into the audit log.
func TestReconcileShowsTheWait(t *testing.T) {
	t.Parallel()

	var none, busyHold, busyOther, busyUnknown job.WaitHold

	busyHold.Reason, busyHold.For = job.WaitUnitBusy, "job-1"
	busyOther.Reason, busyOther.For = job.WaitUnitBusy, "job-2"
	busyUnknown.Reason = job.WaitUnitBusy

	busy, hostile := new(job.BusyError), new(job.BusyError)
	busy.Holder, hostile.Holder = "job-1", "job-1\nlevel=error"

	driver := fmt.Errorf("%w: %w", job.ErrUnitBusy, errFreezeReadBroken)

	tests := []struct {
		name    string
		shown   job.WaitHold
		refusal error
		want    []job.WaitHold
	}{
		{"the first refusal", none, busy, []job.WaitHold{busyHold}},
		{"the same holder", busyHold, busy, nil},
		{"another holder", busyOther, busy, []job.WaitHold{busyHold}},
		{"a refusal with no holder", none, driver, []job.WaitHold{busyUnknown}},
		{"no holder for a job that shows one", busyHold, driver, nil},
		{"a holder that is text", none, hostile, []job.WaitHold{busyUnknown}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := waitPass(t, tt.shown, tt.refusal, nil)
			checkHolds(t, s, tt.want)
		})
	}
}

// TestReconcileKeepsTheRefusalWhenTheWaitFails checks that a job whose wait the
// store cannot write stays queued and waits.
func TestReconcileKeepsTheRefusalWhenTheWaitFails(t *testing.T) {
	t.Parallel()

	s := waitPass(t, job.WaitHold{Reason: job.WaitNone, For: ""}, job.ErrLocked, errHoldWrite)
	if s.applied.Load() != 0 || len(s.holds) != 0 {
		t.Fatalf("applied = %d, holds = %+v; want no change", s.applied.Load(), s.holds)
	}
}
