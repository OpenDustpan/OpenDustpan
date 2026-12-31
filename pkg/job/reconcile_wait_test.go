//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package job_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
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
		if e.Outcome != audit.OutcomeDenied || !strings.Contains(e.Reason, string(want[i].Reason)) ||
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

	held := job.WaitHold{Reason: job.WaitChangeHold, For: "job-3"}
	change := fmt.Errorf("%w: %w", job.ErrChangeHold, &changehold.HeldError{
		Noun: "Workspace", Name: "network", Namespace: "acme", UnitID: "unt-abc", Job: held.For, Running: false,
	})

	driver := fmt.Errorf("%w: %w", job.ErrUnitBusy, errFreezeReadBroken)

	tests := []struct {
		name    string
		shown   job.WaitHold
		refusal error
		want    []job.WaitHold
	}{
		{"a change hold replaces a busy unit", busyHold, change, []job.WaitHold{held}},
		{"the same change hold", held, change, nil},
		{"a change hold without a job", none, job.ErrChangeHold, []job.WaitHold{{Reason: job.WaitChangeHold, For: ""}}},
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

const (
	refusedStart     = job.ReconcileName + ": dispatch refused: "
	activeFreezeText = refusedStart + "a change freeze is active"
	firstFreeze      = activeFreezeText + ": frz-1"
)

// guardCase is one pass over a queued job, with the parts of the reconciler that
// the case changes.
type guardCase struct {
	name string
	edit func(*job.ReconcilerConfig, *queuedStore)
	// holds is the number of waits that the pass writes, and entries the reasons of
	// its denied entries, in order.
	holds   int
	entries []string
}

// guardPass runs the case and checks what the pass wrote. The pass always ends with
// no error and one waiting job.
func guardPass(t *testing.T, tc guardCase, failed int) {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	s := new(queuedStore)
	s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))

	r, err := job.NewReconciler(reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store = defaultsFixture(s)
		c.Namespaces = acmeNamespaces{}
		c.Recheck = noDefaults
		c.Now = freezeTestNow
		tc.edit(c, s)
	}))
	if err != nil {
		t.Fatal(err)
	}

	want := reconcileResult(0, 1)
	want.Failed = failed

	if res, err := r.Reconcile(t.Context()); err != nil || res != want {
		t.Fatalf("Reconcile = %+v, %v; want %+v", res, err, want)
	}

	if len(s.holds) != tc.holds || len(s.denied) != len(tc.entries) || len(s.held) != 0 {
		t.Fatalf("holds = %+v, denials = %+v, held = %+v; want %d and %d", s.holds, s.denied, s.held, tc.holds,
			len(tc.entries))
	}

	if s.applied.Load() != 0 {
		t.Fatal("unexpected dispatch")
	}

	for i, reason := range tc.entries {
		if e := s.denied[i]; e.Outcome != audit.OutcomeDenied || e.Reason != reason {
			t.Errorf("entry = %s, %q; want a denied entry with %q", e.Outcome, e.Reason, reason)
		}
	}
}

// frozenBy returns the store s with the active freeze frz-1.
func frozenBy(s *queuedStore) freezingStore {
	store := defaultsFixture(s)
	store.freezes = []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}

	return store
}

// TestReconcileShowsNoWaitWithoutTheGrant checks that a principal that may not
// change the job writes no wait. The refusal of the dispatch keeps its one entry,
// and the entry says why the job does not show the wait.
//
// Removal test: remove the call of authorizeHousekeeping in hold.
func TestReconcileShowsNoWaitWithoutTheGrant(t *testing.T) {
	t.Parallel()

	const text = "; the job does not show the wait: denied: "
	const denied = text + "housekeeping:job-reconcile may not job:reconcile"
	const undecided = text + "the authorizer could not decide for housekeeping:job-reconcile and job:reconcile"

	for _, tc := range []guardCase{
		{"a freeze", func(c *job.ReconcilerConfig, s *queuedStore) {
			c.Store, c.Authorizer = frozenBy(s), denyingAuthorizer{}
		}, 0, []string{firstFreeze + denied}},
		{"an authorizer that fails", func(c *job.ReconcilerConfig, s *queuedStore) {
			c.Store, c.Authorizer = frozenBy(s), failingAuthorizer{}
		}, 0, []string{firstFreeze + undecided}},
		{"approval defaults that no one can read", func(c *job.ReconcilerConfig, _ *queuedStore) {
			c.Recheck, c.Authorizer = nil, denyingAuthorizer{}
		}, 0, []string{job.ReconcileName + ": cannot verify the approval defaults" + denied}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			guardPass(t, tc, 0)
		})
	}
}

// TestReconcileRecordsAFreezeOfTheStore checks a freeze that starts between the
// check of the reconcile and the write: the store refuses the dispatch, and the
// job shows the freeze with one denied entry.
//
// Removal test: return with no call of denyFrozen in afterRefusedDispatch.
func TestReconcileRecordsAFreezeOfTheStore(t *testing.T) {
	t.Parallel()

	frozen := new(job.FrozenError)
	frozen.Freeze = "frz-1"

	guardPass(t, guardCase{"", func(c *job.ReconcilerConfig, s *queuedStore) {
		c.Store = refusingStore{freezingStore: defaultsFixture(s), refusal: frozen}
	}, 1, []string{firstFreeze}}, 0)
}

// TestReconcileRecordsAFreezeEachPass checks both freeze gates with a visible wait.
//
// Removal test: skip denyFrozen when the job already shows the freeze.
func TestReconcileRecordsAFreezeEachPass(t *testing.T) {
	t.Parallel()

	shows := func(s *queuedStore, freeze string) { s.queued.Wait, s.queued.WaitsFor = job.WaitFrozen, freeze }

	for _, tc := range []guardCase{
		{"the same freeze", func(c *job.ReconcilerConfig, s *queuedStore) {
			shows(s, "frz-1")
			c.Store = frozenBy(s)
		}, 0, []string{firstFreeze}},
		{"the same freeze from the store", func(c *job.ReconcilerConfig, s *queuedStore) {
			shows(s, "frz-1")

			frozen := new(job.FrozenError)
			frozen.Freeze = "frz-1"
			c.Store = refusingStore{freezingStore: defaultsFixture(s), refusal: frozen}
		}, 0, []string{firstFreeze}},
		{"another freeze", func(c *job.ReconcilerConfig, s *queuedStore) {
			shows(s, "frz-0")
			c.Store = frozenBy(s)
		}, 1, []string{firstFreeze}},
		{"another freeze with no ID", func(c *job.ReconcilerConfig, s *queuedStore) {
			shows(s, "frz-1")

			c.Store = refusingStore{freezingStore: defaultsFixture(s), refusal: new(job.FrozenError)}
		}, 0, []string{activeFreezeText}},
		{"another freeze with an ID that is not valid", func(c *job.ReconcilerConfig, s *queuedStore) {
			shows(s, "frz-1")

			frozen := new(job.FrozenError)
			frozen.Freeze = "a b"
			c.Store = refusingStore{freezingStore: defaultsFixture(s), refusal: frozen}
		}, 0, []string{activeFreezeText + ": a b"}},
		{"a failed read", func(c *job.ReconcilerConfig, s *queuedStore) {
			shows(s, "frz-1")

			store := defaultsFixture(s)
			store.err = errFreezeRead
			c.Store = store
		}, 0, []string{refusedStart + "the change freezes could not be read, so the start is refused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			guardPass(t, tc, 0)
		})
	}
}

// TestReconcileGoesOnWhenTheDenialFails checks that a denied entry of a freeze that
// the store cannot write counts one failed job and does not end the pass.
func TestReconcileGoesOnWhenTheDenialFails(t *testing.T) {
	t.Parallel()

	guardPass(t, guardCase{"", func(c *job.ReconcilerConfig, s *queuedStore) {
		s.denyErr = errHoldWrite
		c.Store, c.Authorizer = frozenBy(s), denyingAuthorizer{}
	}, 0, nil}, 1)
}

// TestReconcileFailsARepeatedDenial checks the audit write when the wait did not change.
func TestReconcileFailsARepeatedDenial(t *testing.T) {
	t.Parallel()

	guardPass(t, guardCase{"", func(c *job.ReconcilerConfig, s *queuedStore) {
		s.queued.Wait, s.queued.WaitsFor = job.WaitFrozen, "frz-1"
		s.denyErr = errHoldWrite
		c.Store = frozenBy(s)
	}, 0, nil}, 1)
}
