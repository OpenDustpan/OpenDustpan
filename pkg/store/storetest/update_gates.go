package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// updateGates is the part of the gate store that the start of an update
// reads.
type updateGates interface {
	Gates() gate.Objects[gate.Gate]
	Snapshot(ctx context.Context, scopes []gate.Scope) (gate.Config, error)
	UnitCollection(ctx context.Context, unit collection.UnitRef, id string) (collection.Ref, error)
}

// heldGates is the gate store that updateGatesOf found.
type heldGates struct{ updateGates }

// updateGatesOf returns the gate store of s or of a store that s wraps.
func updateGatesOf(t *testing.T, s any) heldGates {
	t.Helper()

	for range 8 {
		if got, ok := s.(updateGates); ok {
			return heldGates{updateGates: got}
		}

		w, ok := s.(Unwrapper)
		if !ok {
			break
		}

		s = w.Unwrap()
	}

	t.Fatal("the store keeps no gates")

	return heldGates{updateGates: nil}
}

// testUpdateStartGateRevision saves a gate in each scope of the stack after the
// check before the start. The start with the revision of that check fails with
// stack.ErrGatesChanged and changes nothing. A start with the revision of the
// configuration of this moment succeeds.
func testUpdateStartGateRevision(t *testing.T, f fixture) {
	t.Helper()

	gates := updateGatesOf(t, f.s)
	unit := collection.UnitRef{
		Namespace: f.ref.Namespace, Tool: stack.InventoryTool,
		Name: f.ref.Project.String() + "/" + f.ref.Stack.String(),
	}

	held, err := gates.UnitCollection(t.Context(), unit, "")
	if err != nil {
		t.Fatalf("collection of the stack: %v", err)
	}

	unitScope, err := gate.UnitScope(unit.Namespace, unit.Tool, unit.Name)
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	chain := []gate.Scope{
		gate.InstallationScope(), gate.NamespaceScope(unit.Namespace),
		gate.CollectionScope(unit.Namespace, held.Name), unitScope,
	}

	revision := func() string {
		t.Helper()

		cfg, snapErr := gates.Snapshot(t.Context(), chain)
		if snapErr != nil {
			t.Fatalf("snapshot: %v", snapErr)
		}

		rev, revErr := gate.RevisionOf(held.Name, cfg)
		if revErr != nil {
			t.Fatalf("revision: %v", revErr)
		}

		return rev
	}

	u := f.create(t, f.ref, "u1", mutating())
	next := started(t, u)

	for _, scope := range chain {
		before := revision()

		fence := f.fence
		if scope.Level() == gate.LevelInstallation {
			fence = namespace.Fence{Namespace: "", FailoverVersion: 0}
		}

		putStartGate(t, gates.Gates(), scope, fence)

		_, err = f.s.StartUpdate(stack.WithGateRevision(t.Context(), before), next, f.fence)
		if !errors.Is(err, stack.ErrGatesChanged) {
			t.Fatalf("start after a new gate in the scope %s: err = %v, want stack.ErrGatesChanged", scope, err)
		}

		assertUpdate(t, f, u)
	}

	if _, err = f.s.StartUpdate(stack.WithGateRevision(t.Context(), revision()), next, f.fence); err != nil {
		t.Fatalf("start with the revision of this moment: %v", err)
	}
}

// putStartGate saves a deny gate of state.write in scope.
func putStartGate(t *testing.T, gates gate.Objects[gate.Gate], scope gate.Scope, fence namespace.Fence) {
	t.Helper()

	g := gate.Gate{
		Scope: scope, ID: "freeze", Version: 0, DecisionPoint: gate.PointStateWrite, Condition: "", Unless: "",
		Outcome: gate.OutcomeDeny, Message: "Frozen.", Mode: gate.ModeEnforce, OnError: gate.OnErrorFail, Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}

	ns := fence.Namespace
	if ns == "" {
		ns = audit.ServerScope
	}

	if _, err := gates.Put(t.Context(), g, 0, fence, gateEntry(ns, "namespace:manage-gates")); err != nil {
		t.Fatalf("put the gate in the scope %s: %v", scope, err)
	}
}

// testUnstartedEndAppends proves that the end of an update that did not start
// and its audit entry commit together. A hostile entry writes nothing.
func testUnstartedEndAppends(t *testing.T, f fixture) {
	t.Helper()

	// A job can create the update but never start it. There is no claim to
	// check when a person later ends the expired update.
	plan := mutating()
	u := newUpdate(f.ref, "u1", plan, plan.CreatedBy, plan.RestoredFrom)
	u.JobID = "unstarted-job"
	if err := f.s.CreateUpdate(t.Context(), u, UpdateKey(t, f.s, u), f.fence); err != nil {
		t.Fatalf("create job update: %v", err)
	}

	st, err := f.s.GetStack(t.Context(), f.ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	done := u
	done.Status, done.EndedAt, done.EndReason, done.Revision = stack.StatusCanceled, now(), "refused by a gate", u.Revision+1

	entry := func() audit.Entry {
		e := lifecycleEntry(f.ref.Namespace, "unit:write")
		e.At, e.ObjectID = done.EndedAt, st.ID.String()
		e.Changes = []audit.Change{
			{Key: stack.EndChangeUpdate, Old: nil, New: u.ID.String(), Layer: "", TakesEffect: ""},
		}

		return e
	}
	before := len(listAudit(t, f.s, f.ref.Namespace))

	for name, edit := range map[string]func(*audit.Entry){
		"an entry with no subject":      func(e *audit.Entry) { e.Subject = "" },
		"an entry of another namespace": func(e *audit.Entry) { e.Namespace = "other-" + e.Namespace },
		"an entry of another stack":     func(e *audit.Entry) { e.ObjectID = "stk-other" },
		"an entry of another update":    func(e *audit.Entry) { e.Changes[0].New = "upd-other" },
	} {
		e := entry()
		edit(&e)

		if err = f.s.SaveUpdateWithEntry(t.Context(), done, f.fence, e); err == nil {
			t.Fatalf("%s: save err = nil, want a refusal", name)
		}

		assertUpdate(t, f, u)

		if got := len(listAudit(t, f.s, f.ref.Namespace)); got != before {
			t.Fatalf("%s: %d audit entries, want %d", name, got, before)
		}
	}

	if err = f.s.SaveUpdateWithEntry(t.Context(), done, f.fence, entry()); err != nil {
		t.Fatalf("end the update: %v", err)
	}

	assertUpdate(t, f, done)

	// A caller cannot pretend a running update never started.
	running := f.run(t, f.ref, "u2", plan)
	forged := ended(running, stack.StatusCanceled)
	forged.StartedAt, forged.EndReason = u.StartedAt, done.EndReason
	e := entry()
	e.At, e.Changes[0].New = forged.EndedAt, running.ID.String()
	if err = f.s.SaveUpdateWithEntry(t.Context(), forged, f.fence, e); !errors.Is(err, stack.ErrWrongUpdateState) {
		t.Fatalf("end a running update as unstarted: %v, want ErrWrongUpdateState", err)
	}

	assertUpdate(t, f, running)

	if got := len(listAudit(t, f.s, f.ref.Namespace)); got != before+1 {
		t.Fatalf("%d audit entries after the end, want %d", got, before+1)
	}
}

// testUpdateGateFieldsRoundTrip checks that the basis of the create and the
// reason of the end survive.
func testUpdateGateFieldsRoundTrip(t *testing.T, f fixture) {
	t.Helper()

	plan := mutating().WithCreatedByPrincipalID("prn-creator")
	plan.GateBasis = "basis-of-the-create"

	u := f.create(t, f.ref, "u1", plan)
	assertUpdate(t, f, u)

	u.Status, u.EndedAt, u.EndReason, u.Revision = stack.StatusCanceled, now(), "refused by a gate", u.Revision+1
	if err := f.s.SaveUpdate(t.Context(), u, f.fence); err != nil {
		t.Fatalf("save update: %v", err)
	}

	assertUpdate(t, f, u)

	// The history uses a separate query and conversion from GetUpdate.
	listed, err := f.s.ListUpdates(t.Context(), f.ref, stack.Page{Limit: 1, Offset: 0})
	if err != nil || len(listed) != 1 {
		t.Fatalf("list after cancellation: got %d updates, error %v, want one", len(listed), err)
	}

	if got := listed[0]; got.ID != u.ID || got.CreatedByPrincipalID() != plan.CreatedByPrincipalID() ||
		got.GateBasis != plan.GateBasis || got.EndReason != u.EndReason {
		t.Fatalf("listed update %q: creator ID %q, basis %q, reason %q, want %q, %q, %q, %q",
			got.ID, got.CreatedByPrincipalID(), got.GateBasis, got.EndReason,
			u.ID, plan.CreatedByPrincipalID(), plan.GateBasis, u.EndReason)
	}
}
