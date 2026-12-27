package requesttest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	// workspaceName is the workspace of the creates of this file.
	workspaceName = "databases-orders-db"

	toolPulumi = "pulumi"
	stackName  = "databases/orders-db"
)

// Units is one database with the namespace Ours, a published blueprint and the
// collection databases of Ours, and with no unit.
type Units struct {
	Store selfservice.Store
	// Entries returns the audit entries of Ours.
	Entries func(ctx context.Context) ([]audit.Entry, error)
	// Lock sets a manual lock.
	Lock func(ctx context.Context, l manuallock.Lock, fence namespace.Fence, e audit.Entry) error
	// CollectionID is the stable ID of the collection.
	CollectionID string
	Fence        namespace.Fence
}

// submitted stores a create of the unit unit, which does not exist.
func submitted(t *testing.T, st selfservice.Store, fence namespace.Fence, unit string) selfservice.Request {
	t.Helper()

	s := create(name)
	s.Request.UnitName = unit

	req, _, err := st.Submit(t.Context(), s, fence)
	if err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}

	return req
}

// placedUnit returns the provision of the unit of req, a unit of unitTool, in the
// collection databases with the ID collectionID.
func placedUnit(req *selfservice.Request, unitTool, collectionID string) *selfservice.Provision {
	e := entry(Ours)
	e.Action = string(identity.ActionCollectionCreateUnit)
	e.Object = unitTool + ":" + Ours.String() + "/" + req.UnitName
	e.Version, e.RequestID = "from=none;to="+collectionID, "http-request-1"

	return &selfservice.Provision{
		Request: "", Tool: unitTool, Unit: req.UnitName, Ref: req.Ref,
		Blueprint: selfservice.BlueprintRef{Namespace: Ours, Name: blueprint}, Version: 1,
		Collection: collection.Ref{Namespace: Ours, Name: "databases"}, CollectionID: collectionID, Entry: e,
	}
}

// RunUnitRule proves that the entry of the first sharing rule of a new unit names
// the person who made the unit and the HTTP request, as for each other create.
func RunUnitRule(t *testing.T, newUnits func(t *testing.T) *Units) {
	t.Helper()

	for unitTool, unit := range map[string]string{tool: workspaceName, toolPulumi: stackName} {
		t.Run(unitTool, func(t *testing.T) {
			t.Parallel()

			testUnitRule(t, newUnits(t), unitTool, unit)
		})
	}
}

func testUnitRule(t *testing.T, u *Units, unitTool, unit string) {
	t.Helper()

	req := submitted(t, u.Store, u.Fence, unit)
	d := move(&req, selfservice.StateAccepted)
	d.Provision = placedUnit(&req, unitTool, u.CollectionID)

	if _, err := u.Store.Change(t.Context(), d, u.Fence, []audit.Entry{entry(Ours)}); err != nil {
		t.Fatalf("Change() = %v, want nil", err)
	}

	all, err := u.Entries(t.Context())
	if err != nil {
		t.Fatalf("read the audit entries: %v", err)
	}

	if !slices.ContainsFunc(all, func(e audit.Entry) bool {
		return e.Action == "unit:manage-sharing" && e.Object == d.Provision.Entry.Object &&
			e.RequestID == "http-request-1" && strings.Contains(e.Reason, "created by alice")
	}) {
		t.Errorf("no entry of the sharing rule names alice and the HTTP request: %+v", all)
	}
}

// RunUnitLocked proves that a manual lock on the namespace refuses the create of
// a workspace, and that the refused change leaves the request as it was.
func RunUnitLocked(t *testing.T, u *Units) {
	t.Helper()

	req := submitted(t, u.Store, u.Fence, workspaceName)

	e := entry(Ours)
	e.Action, e.Object = "unit:lock", Ours.String()

	lock := manuallock.Lock{
		Since: time.UnixMilli(1_700_000_000_000).UTC(), Target: manuallock.NamespaceTarget(Ours),
		Holder: "alice", Reason: "freeze",
	}
	if err := u.Lock(t.Context(), lock, u.Fence, e); err != nil {
		t.Fatalf("lock the namespace: %v", err)
	}

	d := move(&req, selfservice.StateAccepted)
	d.Provision = placedUnit(&req, tool, u.CollectionID)

	_, err := u.Store.Change(t.Context(), d, u.Fence, []audit.Entry{entry(Ours)})
	if !errors.Is(err, workspace.ErrLocked) {
		t.Fatalf("Change(in a locked namespace) = %v, want workspace.ErrLocked", err)
	}

	got, err := u.Store.Get(t.Context(), req.Ref)
	if err != nil || got.Unit.IsUnit() || got.Version != req.Version {
		t.Errorf("Get() = unit %v, version %d, %v, want the request as before", got.Unit, got.Version, err)
	}
}

// UnitWrite is one write of the store that makes a unit.
type UnitWrite struct {
	Write func(ctx context.Context) error
	Name  string
}

// UnitWrites returns a change and a submit that each make a unit. The change is
// for a create that this function stores.
func UnitWrites(t *testing.T, u *Units) []UnitWrite {
	t.Helper()

	req := submitted(t, u.Store, u.Fence, workspaceName)
	d := move(&req, selfservice.StateAccepted)
	d.Provision = placedUnit(&req, tool, u.CollectionID)

	s := create("other")
	s.Request.UnitName = workspaceName
	s.Provision = placedUnit(&s.Request, tool, u.CollectionID)

	return []UnitWrite{
		{Name: "Change", Write: func(ctx context.Context) error {
			_, err := u.Store.Change(ctx, d, u.Fence, []audit.Entry{entry(Ours)})

			return err
		}},
		{Name: "Submit", Write: func(ctx context.Context) error {
			_, _, err := u.Store.Submit(ctx, s, u.Fence)

			return err
		}},
	}
}
