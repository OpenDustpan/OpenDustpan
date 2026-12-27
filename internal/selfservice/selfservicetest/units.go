package selfservicetest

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
	"opendustpan.org/opendustpan/pkg/namespace"
)

// UnitTxHarness is one fresh, empty database for one case of RunUnitTx.
type UnitTxHarness interface {
	// CreateNamespace creates the namespace name and returns its fence.
	CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error)
	// InTx runs fn with the selfservice.UnitTx of one new transaction, as the
	// store adapter makes it for a submit. It commits when fn returns nil,
	// and rolls back each write of the UnitTx when fn returns an error,
	// which InTx then returns.
	InTx(ctx context.Context, fn func(tx selfservice.UnitTx) error) error
	// Unit returns the unit of tool with the tool's own name in the
	// namespace ns, with its stable unit ID set, and false when none exists.
	Unit(ctx context.Context, ns namespace.Name, tool, name string) (identity.Object, bool, error)
	// CreateCollection creates the collection name in the namespace of fence
	// and returns its stable ID.
	CreateCollection(ctx context.Context, fence namespace.Fence, name collection.Name) (string, error)
	// CollectionOf returns the collection of the unit u, or an empty name.
	CollectionOf(ctx context.Context, u identity.Object) (collection.Name, error)
	// AuditEntries returns the audit entries of the namespace ns, in the
	// order of their append.
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
}

// UnitTxFactory returns a fresh harness for one case of RunUnitTx.
type UnitTxFactory func(t *testing.T) UnitTxHarness

// RunUnitTx executes the suite of selfservice.UnitTx against harnesses from
// newHarness. Every implementation of the wiring runs it.
func RunUnitTx(t *testing.T, newHarness UnitTxFactory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, h UnitTxHarness, p *selfservice.Provision)
	}{
		{"a rollback keeps no unit", testUnitRollback},
		{"a unit is in its collection, and its entry names it", testUnitPlaced},
		{"a name in use is ErrUnitName", testUnitOwned},
		{"a hostile provision makes no unit", testUnitInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			fence, err := h.CreateNamespace(t.Context(), ns)
			if err != nil {
				t.Fatalf("CreateNamespace() = %v", err)
			}

			id, err := h.CreateCollection(t.Context(), fence, unitCollection)
			if err != nil {
				t.Fatalf("CreateCollection() = %v", err)
			}

			p := unitProvision(toolOpenTofu, "databases-orders-db", id)
			tc.run(t, h, &p)
		})
	}
}

const (
	unitCollection collection.Name = "databases"

	toolOpenTofu = "opentofu"
	toolPulumi   = "pulumi"
)

// errRollback makes InTx roll back.
var errRollback = errors.New("roll back")

// unitProvision returns the provision of the unit name of tool, in the
// collection unitCollection with the ID collectionID.
func unitProvision(tool, name, collectionID string) selfservice.Provision {
	e := entry("collection:create-unit", tool+":"+ns.String()+"/"+name)
	e.Version = "from=none;to=" + collectionID + ";blueprint=postgres"

	return selfservice.Provision{
		Request: "req-1", Tool: tool, Unit: name, Ref: ref(),
		Blueprint: selfservice.BlueprintRef{Namespace: ns, Name: "postgres"}, Version: 1,
		Collection: collection.Ref{Namespace: ns, Name: unitCollection}, CollectionID: collectionID, Entry: e,
	}
}

func provisionIn(t *testing.T, h UnitTxHarness, p *selfservice.Provision) (identity.Object, error) {
	t.Helper()

	var got identity.Object

	err := h.InTx(t.Context(), func(tx selfservice.UnitTx) error {
		u, err := tx.Provision(t.Context(), p)
		got = u

		return err
	})

	return got, err
}

// wantNoUnit checks that p made no unit and appended no entry.
func wantNoUnit(t *testing.T, h UnitTxHarness, p *selfservice.Provision, entries int) {
	t.Helper()

	if _, ok, err := h.Unit(t.Context(), ns, p.Tool, p.Unit); err != nil || ok {
		t.Errorf("Unit(%s) = %v, %v, want none", p.Unit, ok, err)
	}

	if got := unitEntries(t, h); len(got) != entries {
		t.Errorf("AuditEntries() has %d entries, want %d", len(got), entries)
	}
}

func unitEntries(t *testing.T, h UnitTxHarness) []audit.Entry {
	t.Helper()

	out, err := h.AuditEntries(t.Context(), ns)
	if err != nil {
		t.Fatalf("AuditEntries() = %v", err)
	}

	return out
}

func testUnitRollback(t *testing.T, h UnitTxHarness, p *selfservice.Provision) {
	t.Helper()

	before := len(unitEntries(t, h))

	err := h.InTx(t.Context(), func(tx selfservice.UnitTx) error {
		if _, err := tx.Provision(t.Context(), p); err != nil {
			t.Fatalf("Provision() = %v", err)
		}

		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("InTx() = %v, want the error of fn", err)
	}

	wantNoUnit(t, h, p, before)
}

func testUnitPlaced(t *testing.T, h UnitTxHarness, workspace *selfservice.Provision) {
	t.Helper()

	stack := unitProvision(toolPulumi, "databases/orders-db", workspace.CollectionID)

	for _, p := range []*selfservice.Provision{workspace, &stack} {
		// Only the server knows the ID of the new unit.
		p.Entry.ObjectID = "id-forged"
		p.Entry.At = time.UnixMilli(1).UTC()

		u, err := provisionIn(t, h, p)
		if err != nil || u.UnitID() == "" || u.Tool() != p.Tool || u.UnitName() != p.Unit {
			t.Fatalf("Provision(%s) = %v, %v, want the unit with its unit ID", p.Tool, u, err)
		}

		got, ok, err := h.Unit(t.Context(), ns, p.Tool, p.Unit)
		if err != nil || !ok || got.UnitID() != u.UnitID() {
			t.Errorf("Unit(%s) = %v, %v, %v, want %v", p.Tool, got, ok, err, u)
		}

		wantPlaced(t, h, p, u)
	}
}

// wantPlaced checks the collection and the audit entry of the new unit u of p.
func wantPlaced(t *testing.T, h UnitTxHarness, p *selfservice.Provision, u identity.Object) {
	t.Helper()

	if in, err := h.CollectionOf(t.Context(), u); err != nil || in != unitCollection {
		t.Errorf("CollectionOf(%s) = %q, %v, want %q", p.Tool, in, err, unitCollection)
	}

	found := slices.ContainsFunc(unitEntries(t, h), func(e audit.Entry) bool {
		return e.Action == p.Entry.Action && e.Object == p.Entry.Object && e.Version == p.Entry.Version &&
			e.ObjectID == u.UnitID() && e.At.After(time.UnixMilli(1_750_000_000_000))
	})
	if !found {
		t.Errorf("AuditEntries() has no entry of the unit %s of %s", u.UnitID(), p.Tool)
	}
}

func testUnitOwned(t *testing.T, h UnitTxHarness, p *selfservice.Provision) {
	t.Helper()

	first, err := provisionIn(t, h, p)
	if err != nil {
		t.Fatalf("Provision() = %v", err)
	}

	other := *p
	other.Request = "req-2"

	if _, err := provisionIn(t, h, &other); !errors.Is(err, selfservice.ErrUnitName) {
		t.Fatalf("Provision(another request) = %v, want ErrUnitName", err)
	}

	if u, ok, err := h.Unit(t.Context(), ns, p.Tool, p.Unit); err != nil || !ok || u.UnitID() != first.UnitID() {
		t.Fatalf("Unit() = %v, %v, %v, want the first unit", u, ok, err)
	}
}

func testUnitInvalid(t *testing.T, h UnitTxHarness, valid *selfservice.Provision) {
	t.Helper()

	before := len(unitEntries(t, h))

	for _, tc := range []struct {
		change func(p *selfservice.Provision)
		want   error
		name   string
	}{
		{func(p *selfservice.Provision) { p.Request = "" }, selfservice.ErrInvalid, "no request"},
		{func(p *selfservice.Provision) { p.Unit = "" }, selfservice.ErrInvalid, "no unit name"},
		{func(p *selfservice.Provision) { p.Ref.Name = "" }, selfservice.ErrInvalid, "no request name"},
		{func(p *selfservice.Provision) { p.Blueprint.Name = "" }, selfservice.ErrInvalid, "no blueprint"},
		{func(p *selfservice.Provision) { p.Version = 0 }, selfservice.ErrInvalid, "no blueprint version"},
		{func(p *selfservice.Provision) { p.Unit = "../orders" }, selfservice.ErrUnitName, "a path as a workspace"},
		{func(p *selfservice.Provision) { p.Unit = "orders\ndb" }, selfservice.ErrUnitName, "a line feed in the name"},
		{func(p *selfservice.Provision) { p.Tool = toolPulumi }, selfservice.ErrUnitName, "a stack with no project"},
		{func(p *selfservice.Provision) { p.Tool = "other" }, selfservice.ErrInvalid, "an unknown tool"},
		{func(p *selfservice.Provision) { p.CollectionID = "" }, collection.ErrNoCollection, "no collection ID"},
		{func(p *selfservice.Provision) { p.Collection.Name = "" }, collection.ErrNoCollection, "no collection"},
		{
			func(p *selfservice.Provision) { p.CollectionID = "col-old" },
			collection.ErrCollectionChanged, "a new collection with the name of the old one",
		},
		{
			func(p *selfservice.Provision) { p.Collection.Name = "gone" },
			collection.ErrNotFound, "a collection that does not exist",
		},
		{func(p *selfservice.Provision) { p.Collection.Namespace = "billing" }, namespace.ErrFenced, "a foreign collection"},
		{func(p *selfservice.Provision) { p.Ref.Namespace = "billing" }, namespace.ErrFenced, "a foreign request"},
		{func(p *selfservice.Provision) { p.Entry.Namespace = "billing" }, audit.ErrInvalidEntry, "a foreign entry"},
		{func(p *selfservice.Provision) { p.Entry.Action = "" }, audit.ErrInvalidEntry, "an entry with no action"},
		{
			func(p *selfservice.Provision) { p.Entry.Version = "from=none;to=col-other" },
			audit.ErrInvalidEntry, "an entry of another collection",
		},
		{
			func(p *selfservice.Provision) { p.Entry.Version = "from=none;to=" + p.CollectionID + "x" },
			audit.ErrInvalidEntry, "an entry of a collection with a longer ID",
		},
		{
			func(p *selfservice.Provision) { p.Entry.Version += ";to=col-other" },
			audit.ErrInvalidEntry, "an entry of two collections",
		},
		{
			func(p *selfservice.Provision) { p.Entry.Version += ";from=col-other" },
			audit.ErrInvalidEntry, "an entry with two old collections",
		},
		{func(p *selfservice.Provision) { p.Entry.Action = "unit:delete" }, audit.ErrInvalidEntry, "another action"},
		{
			func(p *selfservice.Provision) { p.Entry.Object = "opentofu:payments/other" },
			audit.ErrInvalidEntry, "an entry of another unit",
		},
		{
			func(p *selfservice.Provision) { p.Entry.Outcome = audit.OutcomeDenied },
			audit.ErrInvalidEntry, "an entry of a refusal",
		},
		{
			func(p *selfservice.Provision) { p.Entry.Kind = audit.KindReadAccess },
			audit.ErrInvalidEntry, "an entry of a read",
		},
		{
			func(p *selfservice.Provision) {
				p.Entry.Changes = []audit.Change{{Key: "apply-job", Old: nil, New: "job-1", Layer: "", TakesEffect: ""}}
			},
			audit.ErrInvalidEntry, "an entry with a fact of an apply",
		},
	} {
		p := *valid
		tc.change(&p)

		// The entry follows the unit, so that only the case itself is wrong. An
		// entry with a line feed fails for a reason of its own.
		if !strings.Contains(p.Unit, "\n") && (p.Tool != valid.Tool || p.Unit != valid.Unit) {
			p.Entry.Object = p.Tool + ":" + ns.String() + "/" + p.Unit
		}

		if p.CollectionID != valid.CollectionID {
			p.Entry.Version = "from=none;to=" + p.CollectionID
		}

		if _, err := provisionIn(t, h, &p); !errors.Is(err, tc.want) {
			t.Errorf("Provision(%s) = %v, want %v", tc.name, err, tc.want)
		}

		if p.Unit != "" {
			wantNoUnit(t, h, &p, before)
		}
	}
}

// provisionOf returns the provision of the workspace name for the request ref()
// in the collection of f.
func provisionOf(f fixture, name string) *selfservice.Provision {
	p := unitProvision(toolOpenTofu, name, f.collection)
	p.Request = ""

	return &p
}

const newWorkspace = "databases-new"

// unmadeCreate stores a create through the API whose unit does not exist yet.
func unmadeCreate(t *testing.T, h Harness, f fixture) selfservice.Request {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Request.Unit, s.Request.UnitName = identity.Object{}, newWorkspace
	req, _ := submit(t, h, s, f)

	return req
}

func testChangeProvisions(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req := unmadeCreate(t, h, f)
	c := change(&req, selfservice.StateAccepted)
	c.Provision = provisionOf(f, newWorkspace)

	mustChange(t, h, f, c)

	first := get(t, h)

	u, ok, err := h.Domain.Unit(t.Context(), ns, toolOpenTofu, newWorkspace)
	if err != nil || !ok || u.UnitID() == "" || first.Unit != u {
		t.Fatalf("Unit() = %v, %v, %v, want the unit of the request %v", u, ok, err, first.Unit)
	}

	entries := unitCreates(t, h)

	// The start operation can run again after its commit, with an old read or
	// with a new one.
	again := []audit.Entry{entry(selfservice.ActionSelfServiceRequest, "payments/postgres")}
	if _, err := h.Requests.Change(t.Context(), c, f.fence, again); !errors.Is(err, selfservice.ErrConflict) {
		t.Fatalf("Change(again, old version) = %v, want ErrConflict", err)
	}

	c.Version = first.Version
	mustChange(t, h, f, c)

	second := get(t, h)
	if second.Unit != u {
		t.Fatalf("unit after a second change = %v, want %v", second.Unit, u)
	}

	otherTool := *c.Provision
	otherTool.Tool = toolPulumi
	c.Version, c.Provision = second.Version, &otherTool

	if _, err := h.Requests.Change(t.Context(), c, f.fence, again); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Change(a unit of another tool) = %v, want ErrInvalid", err)
	}

	if got := unitCreates(t, h); entries != 1 || got != 1 {
		t.Fatalf("entries of the create of a unit = %d, then %d, want 1", entries, got)
	}
}

// loseUnit makes the unit of a create, deletes it, checks that the create gets no
// other unit, and ends the create. It returns the request.
func loseUnit(t *testing.T, h Harness, f fixture) selfservice.Request {
	t.Helper()

	req := unmadeCreate(t, h, f)
	c := change(&req, selfservice.StateAccepted)
	c.Provision = provisionOf(f, newWorkspace)

	mustChange(t, h, f, c)

	first := get(t, h)
	if err := h.Domain.DeleteUnit(t.Context(), f.fence, first.Unit); err != nil {
		t.Fatalf("DeleteUnit() = %v", err)
	}

	c.Version = first.Version

	again := []audit.Entry{entry(selfservice.ActionSelfServiceRequest, "payments/postgres")}
	if _, err := h.Requests.Change(t.Context(), c, f.fence, again); !errors.Is(err, selfservice.ErrUnitDeleted) {
		t.Fatalf("Change(after a delete of the unit) = %v, want ErrUnitDeleted", err)
	}

	if _, ok, err := h.Domain.Unit(t.Context(), ns, toolOpenTofu, newWorkspace); err != nil || ok {
		t.Fatalf("Unit() = %v, %v, want no second unit", ok, err)
	}

	// Also a unit that exists does not take the place of the deleted one.
	other := change(&first, selfservice.StateAccepted)
	other.Unit = f.unit

	if _, err := h.Requests.Change(t.Context(), other, f.fence, again); !errors.Is(err, selfservice.ErrUnitDeleted) {
		t.Fatalf("Change(to another unit) = %v, want ErrUnitDeleted", err)
	}

	end := change(&first, selfservice.StateFailed)
	end.Reason = "the unit was deleted"
	mustChange(t, h, f, end)

	return get(t, h)
}

// testTakenOverUnit deletes a unit that a later revision took over. That revision
// gets no other unit.
func testTakenOverUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req := unmadeCreate(t, h, f)
	c := change(&req, selfservice.StateAccepted)
	c.Provision = provisionOf(f, newWorkspace)
	mustChange(t, h, f, c)

	next, rev := submit(t, h, gitSubmission(f, get(t, h), 1), f)
	c.Version, c.Number = next.Version, rev.Number
	wantNoOtherUnit(t, h, f, &next, c)
}

// testUpdateDeletedUnit deletes the unit before and after the submit of an update.
// The update does not move to another unit.
func testUpdateDeletedUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	failed := loseUnit(t, h, f)
	next, rev := submit(t, h, submission(f, failed, selfservice.OperationUpdate, "small"), f)
	wantUnitDeleted(t, h, f, &next, rev.Number)

	if err := h.Domain.RestoreUnit(t.Context(), f.fence, failed.Unit); err != nil {
		t.Fatalf("RestoreUnit() = %v", err)
	}

	end := change(&next, selfservice.StateFailed)
	end.Number, end.Reason = rev.Number, "the unit was deleted"
	mustChange(t, h, f, end)

	next, rev = submit(t, h, submission(f, get(t, h), selfservice.OperationUpdate, "small"), f)
	if err := h.Domain.DeleteUnit(t.Context(), f.fence, next.Unit); err != nil {
		t.Fatalf("DeleteUnit() = %v", err)
	}

	wantUnitDeleted(t, h, f, &next, rev.Number)
}

// wantUnitDeleted checks that the revision number of req does not move to f.unit.
func wantUnitDeleted(t *testing.T, h Harness, f fixture, req *selfservice.Request, number int) {
	t.Helper()

	c := change(req, selfservice.StateAccepted)
	c.Unit, c.Number = f.unit, number

	_, err := h.Requests.Change(t.Context(), c, f.fence, []audit.Entry{
		entry(selfservice.ActionSelfServiceRequest, "payments/postgres"),
	})
	if !errors.Is(err, selfservice.ErrUnitDeleted) {
		t.Fatalf("Change(to another unit) = %v, want ErrUnitDeleted", err)
	}
}

// testChangeDeletedUnit deletes the unit of a create in flight. No later run of
// the start operation gets another unit. The next create makes one, and the
// request keeps the ID of the deleted unit until then.
func testChangeDeletedUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	failed := loseUnit(t, h, f)

	next, rev := submit(t, h, submission(f, failed, selfservice.OperationCreate, "small"), f)
	if next.Unit.UnitID() != failed.Unit.UnitID() {
		t.Fatalf("unit ID of the new create = %q, want %q", next.Unit.UnitID(), failed.Unit.UnitID())
	}

	c := change(&next, selfservice.StateAccepted)
	c.Provision, c.Number = provisionOf(f, newWorkspace), rev.Number
	mustChange(t, h, f, c)

	made := get(t, h)
	if made.Unit.UnitID() == "" || made.Unit.UnitID() == failed.Unit.UnitID() {
		t.Fatalf("unit after the new create = %v, want a new unit", made.Unit)
	}

	wantNoOtherUnit(t, h, f, &made, c)
}

// wantNoOtherUnit deletes the unit of req, and checks that a second run of the
// change c gets no other one.
func wantNoOtherUnit(t *testing.T, h Harness, f fixture, req *selfservice.Request, c selfservice.RevisionChange) {
	t.Helper()

	if err := h.Domain.DeleteUnit(t.Context(), f.fence, req.Unit); err != nil {
		t.Fatalf("DeleteUnit() = %v", err)
	}

	// The refusal is about the deleted unit, also when its name is in use again.
	if _, err := h.Domain.CreateUnit(t.Context(), f.fence, toolOpenTofu, newWorkspace); err != nil {
		t.Fatalf("CreateUnit() = %v", err)
	}

	c.Version = req.Version

	_, err := h.Requests.Change(t.Context(), c, f.fence, []audit.Entry{
		entry(selfservice.ActionSelfServiceRequest, "payments/postgres"),
	})
	if !errors.Is(err, selfservice.ErrUnitDeleted) {
		t.Fatalf("Change(after a delete of the unit) = %v, want ErrUnitDeleted", err)
	}
}

// testSubmitDeletedUnit makes the unit of the next create in its submit.
func testSubmitDeletedUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	failed := loseUnit(t, h, f)
	s := submission(f, failed, selfservice.OperationCreate, "small")
	s.Provision = provisionOf(f, newWorkspace)

	next, _ := submit(t, h, s, f)
	if next.Unit.UnitID() == "" || next.Unit.UnitID() == failed.Unit.UnitID() {
		t.Fatalf("unit of the new create = %v, want a new unit", next.Unit)
	}
}

// testRecordDeletedUnit records a unit that exists for the next create, in place
// of the deleted one.
func testRecordDeletedUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	failed := loseUnit(t, h, f)
	next, rev := submit(t, h, submission(f, failed, selfservice.OperationCreate, "small"), f)

	c := change(&next, selfservice.StateAccepted)
	c.Unit, c.Number = f.unit, rev.Number
	mustChange(t, h, f, c)

	if got := get(t, h); got.Unit != f.unit {
		t.Fatalf("unit of the new create = %v, want %v", got.Unit, f.unit)
	}
}

// testChangeRestoredUnit restores the deleted unit between the next submit and
// its start. The request keeps that unit, so its name is not in the way.
func testChangeRestoredUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	failed := loseUnit(t, h, f)
	next, rev := submit(t, h, submission(f, failed, selfservice.OperationCreate, "small"), f)

	if err := h.Domain.RestoreUnit(t.Context(), f.fence, failed.Unit); err != nil {
		t.Fatalf("RestoreUnit() = %v", err)
	}

	c := change(&next, selfservice.StateAccepted)
	c.Provision, c.Number = provisionOf(f, newWorkspace), rev.Number
	mustChange(t, h, f, c)

	kept := get(t, h)
	if kept.Unit != failed.Unit {
		t.Fatalf("unit after the restore = %v, want %v", kept.Unit, failed.Unit)
	}

	// This revision got the unit too.
	wantNoOtherUnit(t, h, f, &kept, c)
}

// unitCreates counts the audit entries of the creates of a unit.
func unitCreates(t *testing.T, h Harness) int {
	t.Helper()

	all, err := h.Domain.AuditEntries(t.Context(), ns)
	if err != nil {
		t.Fatalf("AuditEntries() = %v", err)
	}

	n := 0

	for i := range all {
		if all[i].Action == "collection:create-unit" {
			n++
		}
	}

	return n
}

func testChangeProvisionRefused(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req := unmadeCreate(t, h, f)

	for _, tc := range []struct {
		change func(c *selfservice.RevisionChange)
		want   error
		name   string
	}{
		{func(c *selfservice.RevisionChange) { c.Unit = f.unit }, selfservice.ErrInvalid, "next to a unit"},
		{func(c *selfservice.RevisionChange) { c.To = selfservice.StateFailed }, selfservice.ErrInvalid, "at the end"},
		{func(c *selfservice.RevisionChange) { c.Provision.Tool = "" }, selfservice.ErrInvalid, "no tool"},
		{func(c *selfservice.RevisionChange) { c.Provision.Unit = "other" }, selfservice.ErrInvalid, "another name"},
		{func(c *selfservice.RevisionChange) { c.Provision.Ref.Name = "x" }, selfservice.ErrInvalid, "another request"},
		{func(c *selfservice.RevisionChange) { c.Provision.Blueprint.Name = "x" }, selfservice.ErrInvalid, "blueprint"},
		{func(c *selfservice.RevisionChange) { c.Provision.Version = 2 }, selfservice.ErrInvalid, "another version"},
		{
			func(c *selfservice.RevisionChange) {
				c.Provision.CollectionID, c.Provision.Entry.Version = "col-old", "from=none;to=col-old"
			},
			collection.ErrCollectionChanged, "a collection that is gone",
		},
	} {
		c := change(&req, selfservice.StateAccepted)
		c.Provision = provisionOf(f, newWorkspace)
		tc.change(&c)

		_, err := h.Requests.Change(t.Context(), c, f.fence, []audit.Entry{
			entry(selfservice.ActionSelfServiceRequest, "payments/postgres"),
		})
		if !errors.Is(err, tc.want) {
			t.Errorf("Change(%s) = %v, want %v", tc.name, err, tc.want)
		}
	}

	if _, ok, err := h.Domain.Unit(t.Context(), ns, toolOpenTofu, newWorkspace); err != nil || ok {
		t.Errorf("Unit() after the refused changes = %v, %v, want none", ok, err)
	}

	if got := get(t, h); got.Version != req.Version || got.Unit.IsUnit() {
		t.Errorf("Get() = version %d, unit %v, want version %d and no unit", got.Version, got.Unit, req.Version)
	}
}
