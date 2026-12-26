package manuallocktest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// pendingCap is a cap of pending versions that no case reaches.
const pendingCap = 100

// unlockedFixture returns a fixture whose web unit is in a collection and
// allows an unlocked write.
func unlockedFixture(t *testing.T, s Store) *fixture {
	t.Helper()

	f := newFixture(t, s)
	f.put(t, f.web, f.payments)

	on := namespace.Overrides{Forced: false, Unlocked: true}
	e := auditFor(f.ns.Fence())
	e.Action = "namespace:set-overrides"
	e.Object = f.ns.Name.String()

	if err := s.SetOverridesRecording(t.Context(), f.ns.Name, on, f.ns.Fence(), e); err != nil {
		t.Fatalf("SetOverridesRecording: %v", err)
	}

	w := f.workspaceOf(t, s)
	w.Overrides = on
	w.Revision++

	if err := s.SaveWorkspace(t.Context(), w, f.ns.Fence()); err != nil {
		t.Fatalf("SaveWorkspace with the switch on: %v", err)
	}

	return f
}

// unlockedVersion returns a pending version of the web unit of f that names no
// tool lock.
func (f *fixture) unlockedVersion(t *testing.T, s Store) workspace.StateVersion {
	t.Helper()

	tok, err := token.New()
	if err != nil {
		t.Fatalf("new upload capability: %v", err)
	}

	var sv workspace.StateVersion

	sv.ID = workspace.StateVersionID(ident.NewID("sv-"))
	sv.Workspace = f.workspaceOf(t, s).ID
	sv.Holder, sv.UnlockedWrite = "ci", true
	sv.Lineage, sv.Serial, sv.Status = "l1", 1, workspace.StatusPending
	sv.CreatedAt, sv.UploadExpiresAt = now(), now().Add(workspace.UploadWindow)
	sv.Upload = tok.Digest()

	return sv
}

// eachCover returns the lock objects that cover the web unit of f: the unit, its
// collection and its namespace.
func (f *fixture) eachCover() []manuallock.Target {
	return []manuallock.Target{
		manuallock.UnitTarget(
			f.web,
		),
		manuallock.CollectionTarget(f.payments.Ref),
		manuallock.NamespaceTarget(f.ns.Name),
	}
}

// refusedByManualLock reports whether err is the refusal of a manual lock.
func refusedByManualLock(err error) bool {
	return errors.Is(err, workspace.ErrLocked) && errors.Is(err, manuallock.ErrLocked)
}

// testUnlockedDeclare proves that the store refuses the declare of an unlocked
// write while a manual lock covers the workspace. No service checks the lock
// first in this case.
func testUnlockedDeclare(t *testing.T, s Store) {
	t.Helper()

	f := unlockedFixture(t, s)

	for _, target := range f.eachCover() {
		f.lock(t, target, alice, testReason)

		err := s.CreateStateVersion(t.Context(), f.unlockedVersion(t, s), f.ns.Fence(), pendingCap)
		if !refusedByManualLock(err) {
			t.Fatalf("unlocked declare under a %s lock = %v, want both lock errors", target.Kind, err)
		}

		f.forceRemove(t, target)
	}

	if err := s.CreateStateVersion(t.Context(), f.unlockedVersion(t, s), f.ns.Fence(), pendingCap); err != nil {
		t.Fatalf("unlocked declare with no manual lock = %v, want nil", err)
	}
}

// testUnlockedFinalize proves that a manual lock that commits after the declare
// of an unlocked write stops its finalize, and that the write goes on after the
// lock is removed.
func testUnlockedFinalize(t *testing.T, s Store) {
	t.Helper()

	f := unlockedFixture(t, s)
	sv := f.unlockedVersion(t, s)

	if err := s.CreateStateVersion(t.Context(), sv, f.ns.Fence(), pendingCap); err != nil {
		t.Fatalf("CreateStateVersion: %v", err)
	}

	sv.Status, sv.FinalizedAt = workspace.StatusFinalized, now().Add(time.Hour)
	sv.Content, sv.Size = blob.Key("state/"+sv.Workspace.String()+"/"+sv.ID.String()+"/a1"), 1
	sv.ClientEncrypted = workspace.NewClientEncrypted(false)

	if _, err := s.RecordUploadAttempt(t.Context(), sv.ID, sv.Content, f.ns.Fence()); err != nil {
		t.Fatalf("RecordUploadAttempt: %v", err)
	}

	for _, target := range f.eachCover() {
		f.lock(t, target, alice, testReason)

		if err := s.FinalizeStateVersion(t.Context(), sv, f.ns.Fence()); !refusedByManualLock(err) {
			t.Fatalf("finalize under a %s lock = %v, want both lock errors", target.Kind, err)
		}

		if _, err := s.CurrentStateVersion(t.Context(), sv.Workspace); !errors.Is(err, workspace.ErrNoState) {
			t.Fatalf("current after a refused finalize = %v, want ErrNoState", err)
		}

		f.forceRemove(t, target)
	}

	if err := s.FinalizeStateVersion(t.Context(), sv, f.ns.Fence()); err != nil {
		t.Fatalf("finalize with no manual lock = %v, want nil", err)
	}
}
