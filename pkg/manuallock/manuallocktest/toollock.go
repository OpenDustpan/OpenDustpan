package manuallocktest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// toolLock returns a tool lock with the ID id, taken at the time of the suite.
func toolLock(id string) workspace.Lock {
	return workspace.Lock{TokenID: "", JobID: "", LockedAt: now(), ID: id, Holder: "ci", Reason: "plan"}
}

// noToolLock returns the value of a workspace with no tool lock.
func noToolLock() workspace.Lock {
	return workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""}
}

// workspaceOf reads the workspace of the web unit of f.
func (f *fixture) workspaceOf(t *testing.T, s Store) workspace.Workspace {
	t.Helper()

	w, err := s.GetWorkspace(t.Context(), workspace.Ref{Namespace: f.ns.Name, Name: mustWorkspaceName(t, f.web.Name)})
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}

	return w
}

// testToolLockUnderManualLock proves that the store refuses, in the transaction
// of the save, a tool lock that a write takes while a manual lock covers the
// workspace. The service checks the manual lock in a transaction of its own
// first; this case is the lock that commits between that check and the save.
// Each lock object covers the workspace: the unit, its collection and its
// namespace.
func testToolLockUnderManualLock(t *testing.T, s Store) {
	t.Helper()

	f := newFixture(t, s)
	f.put(t, f.web, f.payments)

	for _, target := range []manuallock.Target{
		manuallock.UnitTarget(f.web), manuallock.CollectionTarget(f.payments.Ref), manuallock.NamespaceTarget(f.ns.Name),
	} {
		f.lock(t, target, alice, testReason)

		w := f.workspaceOf(t, s)
		w.Revision++
		w.Lock = toolLock("lock-under")

		err := s.SaveWorkspace(t.Context(), w, f.ns.Fence())
		if !errors.Is(err, workspace.ErrLocked) || !errors.Is(err, manuallock.ErrLocked) {
			t.Fatalf(
				"tool lock under a %s lock = %v, want workspace.ErrLocked and manuallock.ErrLocked",
				target.Kind,
				err,
			)
		}

		var locked *manuallock.LockedError
		if !errors.As(err, &locked) || locked.Lock.Holder != alice || locked.Lock.Reason != testReason {
			t.Fatalf("the refusal = %v, want the holder and the reason of the manual lock", err)
		}

		if got := f.workspaceOf(t, s); got.Lock.Locked() {
			t.Fatalf("the workspace after the refused save holds %+v, want no tool lock", got.Lock)
		}

		f.forceRemove(t, target)
	}

	// A tool lock with no ID does not match the empty lock ID of a workspace
	// with no tool lock: it is a new lock too.
	f.lock(t, manuallock.UnitTarget(f.web), alice, testReason)

	w := f.workspaceOf(t, s)
	w.Revision++
	w.Lock = toolLock("")

	if err := s.SaveWorkspace(t.Context(), w, f.ns.Fence()); !errors.Is(err, manuallock.ErrLocked) {
		t.Fatalf("tool lock with no ID under a unit lock = %v, want manuallock.ErrLocked", err)
	}
}

// testToolLockPhasePass proves that a phase that started before the manual lock
// takes the tool lock, and that a phase that started at or after it, or a
// request with no job, does not.
func testToolLockPhasePass(t *testing.T, s Store) {
	t.Helper()

	f := newFixture(t, s)
	f.lock(t, manuallock.UnitTarget(f.web), alice, testReason)

	lockedAt := now()

	cases := []struct {
		name    string
		started time.Time
		want    bool
	}{
		{"phase that started after the lock", lockedAt.Add(time.Hour), false},
		{"phase that started at the time of the lock", lockedAt, false},
		{"request with no job", time.Time{}, false},
		{"phase that started before the lock", lockedAt.Add(-time.Hour), true},
	}

	for _, tc := range cases {
		w := f.workspaceOf(t, s)
		w.Revision++
		w.Lock = toolLock("lock-phase")

		err := s.SaveWorkspace(workspace.WithLockPass(t.Context(), tc.started), w, f.ns.Fence())
		if tc.want {
			if err != nil {
				t.Fatalf("%s: save = %v, want it to pass the lock", tc.name, err)
			}

			continue
		}

		if !errors.Is(err, workspace.ErrLocked) {
			t.Fatalf("%s: save = %v, want workspace.ErrLocked", tc.name, err)
		}
	}
}

// testToolLockHeldBeforeManualLock proves that a tool lock taken before the
// manual lock keeps working: the holder writes under it and releases it. A
// manual lock never stops the holder of the tool lock.
func testToolLockHeldBeforeManualLock(t *testing.T, s Store) {
	t.Helper()

	f := newFixture(t, s)

	w := f.workspaceOf(t, s)
	w.Revision++
	w.Lock = toolLock("lock-before")

	if err := s.SaveWorkspace(t.Context(), w, f.ns.Fence()); err != nil {
		t.Fatalf("take the tool lock before the manual lock: %v", err)
	}

	f.lock(t, manuallock.UnitTarget(f.web), alice, testReason)

	w.Revision++
	w.Lock.Reason = "apply"

	if err := s.SaveWorkspace(t.Context(), w, f.ns.Fence()); err != nil {
		t.Fatalf("a write under the held tool lock = %v, want it to pass", err)
	}

	w.Revision++
	w.Lock = noToolLock()

	if err := s.SaveWorkspace(t.Context(), w, f.ns.Fence()); err != nil {
		t.Fatalf("release the held tool lock = %v, want it to pass", err)
	}

	if got, err := s.GetLock(t.Context(), manuallock.UnitTarget(f.web)); err != nil || got.Holder != alice {
		t.Errorf("manual lock after the release of the tool lock = %+v, %v; want it to stay", got, err)
	}
}
