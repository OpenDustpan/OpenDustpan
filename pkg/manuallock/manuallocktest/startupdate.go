package manuallocktest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// startFixture is a fixture with one Pulumi stack in the collection payments.
type startFixture struct {
	*fixture

	ref  stack.Ref
	unit collection.UnitRef
}

func newStartFixture(t *testing.T, s Store) startFixture {
	t.Helper()

	f := newFixture(t, s)
	st := newPulumiStack(f.ns.Name, "web", "dev")

	if err := s.CreateStack(t.Context(), st, f.ns.Fence()); err != nil {
		t.Fatalf("CreateStack: %v", err)
	}

	unit := collection.UnitRef{Namespace: f.ns.Name, Tool: toolPulumi, Name: "web/dev"}
	f.put(t, unit, f.payments)

	return startFixture{fixture: f, ref: st.Ref, unit: unit}
}

// create stores a new update of the stack of f that has not started.
func (f startFixture) create(t *testing.T, kind stack.UpdateKind, dryRun bool) stack.Update {
	t.Helper()

	u := stack.Update{
		TokenID:         "",
		JournalVersion:  0,
		CreatedAt:       now(),
		StartedAt:       time.Time{},
		EndedAt:         time.Time{},
		ReadAt:          time.Time{},
		Lease:           stack.Lease{ExpiresAt: time.Time{}, Digest: token.Digest{}},
		ID:              stack.UpdateID(ident.NewID("")),
		Kind:            kind,
		Status:          stack.StatusNotStarted,
		Ref:             f.ref,
		DryRun:          dryRun,
		Version:         0,
		Revision:        1,
		CreatedBy:       "",
		JobID:           "",
		JobClaim:        stack.JobClaim{Operation: "", Token: 0, Fence: 0},
		GitHead:         "",
		CLIVersion:      "",
		RestoredFrom:    0,
		CheckpointBytes: 0,
	}

	key := stack.UpdateKey{NewKey: noItemKey}
	if err := f.s.CreateUpdate(t.Context(), u, key, f.ns.Fence()); err != nil {
		t.Fatalf("CreateUpdate: %v", err)
	}

	return u
}

// start starts u in the store with ctx, as the update service does.
func (f startFixture) start(ctx context.Context, t *testing.T, u stack.Update) (stack.Update, error) {
	t.Helper()

	tok, err := token.New()
	if err != nil {
		t.Fatalf("new lease token: %v", err)
	}

	u.Status = stack.StatusRunning
	u.StartedAt = now()
	u.Lease = stack.Lease{ExpiresAt: now().Add(stack.DefaultLease), Digest: tok.Digest()}
	u.Revision++

	return f.s.StartUpdate(ctx, u, f.ns.Fence())
}

// checkNotStarted checks that u is stored as it was before the refused start
// and that the stack has no running update.
func (f startFixture) checkNotStarted(t *testing.T, u stack.Update) {
	t.Helper()

	got, err := f.s.GetUpdate(t.Context(), f.ref, u.ID)
	if err != nil || got.Status != stack.StatusNotStarted || got.Version != 0 || got.Revision != u.Revision {
		t.Fatalf("update after the refused start = %+v, %v; want it unchanged", got, err)
	}

	if _, err := f.s.ActiveUpdate(t.Context(), f.ref); !errors.Is(err, stack.ErrUpdateNotFound) {
		t.Fatalf("ActiveUpdate after the refused start = %v, want ErrUpdateNotFound", err)
	}
}

// testStartUnderManualLock proves that the store refuses, in the transaction of
// the start, a mutating update that starts while a manual lock covers the
// stack. The service checks the manual lock in a transaction of its own first;
// this case is the lock that commits between that check and the start. Each
// lock object covers the stack: the unit, its collection and its namespace.
func testStartUnderManualLock(t *testing.T, s Store) {
	t.Helper()

	f := newStartFixture(t, s)

	for _, target := range []manuallock.Target{
		manuallock.UnitTarget(f.unit), manuallock.CollectionTarget(f.payments.Ref),
		manuallock.NamespaceTarget(f.ns.Name),
	} {
		f.lock(t, target, alice, testReason)

		u := f.create(t, stack.KindUpdate, false)

		_, err := f.start(t.Context(), t, u)
		if !errors.Is(err, stack.ErrUpdateConflict) || !errors.Is(err, manuallock.ErrLocked) {
			t.Fatalf("start under a %s lock = %v, want stack.ErrUpdateConflict and manuallock.ErrLocked",
				target.Kind, err)
		}

		var locked *manuallock.LockedError
		if !errors.As(err, &locked) || locked.Lock.Holder != alice || locked.Lock.Reason != testReason ||
			locked.Unit != f.unit {
			t.Fatalf("the refusal = %v, want the unit, the holder and the reason of the manual lock", err)
		}

		f.checkNotStarted(t, u)
		f.forceRemove(t, target)

		// The refused start took no version and no lock: the same update
		// starts after the manual lock goes.
		running, err := f.start(t.Context(), t, u)
		if err != nil {
			t.Fatalf("start after the %s lock goes: %v", target.Kind, err)
		}

		f.end(t, running)
	}
}

// end ends the running update u.
func (f startFixture) end(t *testing.T, u stack.Update) {
	t.Helper()

	u.Status = stack.StatusSucceeded
	u.EndedAt = now()
	u.Lease = stack.Lease{ExpiresAt: time.Time{}, Digest: token.Digest{}}
	u.Revision++

	if err := f.s.SaveUpdate(t.Context(), u, f.ns.Fence()); err != nil {
		t.Fatalf("SaveUpdate: %v", err)
	}
}

// testStartPhasePass proves that a phase that started before the manual lock
// starts its update, and that a phase that started at or after it, or a request
// with no job, does not.
func testStartPhasePass(t *testing.T, s Store) {
	t.Helper()

	f := newStartFixture(t, s)
	f.lock(t, manuallock.UnitTarget(f.unit), alice, testReason)

	for _, tc := range phaseCases() {
		u := f.create(t, stack.KindUpdate, false)

		_, err := f.start(stack.WithLockPass(t.Context(), tc.started), t, u)
		if tc.want {
			if err != nil {
				t.Fatalf("%s: start = %v, want it to pass the lock", tc.name, err)
			}

			continue
		}

		if !errors.Is(err, manuallock.ErrLocked) {
			t.Fatalf("%s: start = %v, want manuallock.ErrLocked", tc.name, err)
		}
	}
}

// testStartNotStopped proves that a manual lock stops neither the start of a
// preview or a dry run, which write no state, nor the save of an update that
// started before the lock.
func testStartNotStopped(t *testing.T, s Store) {
	t.Helper()

	f := newStartFixture(t, s)

	running, err := f.start(t.Context(), t, f.create(t, stack.KindUpdate, false))
	if err != nil {
		t.Fatalf("start before the manual lock: %v", err)
	}

	f.lock(t, manuallock.UnitTarget(f.unit), alice, testReason)

	preview, dryRun := f.create(t, stack.KindPreview, false), f.create(t, stack.KindUpdate, true)

	if _, err := f.start(t.Context(), t, preview); err != nil {
		t.Fatalf("start of a preview under a manual lock = %v, want it to pass", err)
	}

	if _, err := f.start(t.Context(), t, dryRun); err != nil {
		t.Fatalf("start of a dry run under a manual lock = %v, want it to pass", err)
	}

	f.end(t, running)
}

// noItemKey is the item key function of an update whose key no case reads. It
// writes no record.
func noItemKey(_ context.Context, _ secret.ItemKeyTx, _ secret.ItemRef, _ namespace.Fence) (secret.ItemKey, error) {
	var none secret.ItemKey

	return none, nil
}
