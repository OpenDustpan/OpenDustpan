package requesttest

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Crash is one database with the namespace Ours, a published blueprint and the
// collection databases of Ours, and with no unit.
type Crash struct {
	// Store is the store of a server that runs.
	Store selfservice.Store
	// Dying returns the store of a server that calls die inside the transaction
	// of a change, after it wrote the unit and before the commit.
	Dying func(die func()) selfservice.Store
	// Count returns the count of rows of a table.
	Count func(ctx context.Context, table string) (int, error)
	// CollectionID is the stable ID of the collection.
	CollectionID string
	Fence        namespace.Fence
}

// RunCrash proves that a server which stops after it made the unit, and before
// the commit, leaves no unit, and that the next run of the start operation makes
// exactly one unit, which the request names.
func RunCrash(t *testing.T, c *Crash) {
	t.Helper()

	const workspace = "databases-orders-db"

	s := create(name)
	s.Request.UnitName = workspace

	req, _, err := c.Store.Submit(t.Context(), s, c.Fence)
	if err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}

	d := move(&req, selfservice.StateAccepted)
	d.Provision = &selfservice.Provision{
		Request:   "",
		Tool:      tool,
		Unit:      workspace,
		Ref:       req.Ref,
		Blueprint: selfservice.BlueprintRef{Namespace: Ours, Name: blueprint},
		Version:   1,
		Collection: collection.Ref{
			Namespace: Ours,
			Name:      "databases",
		},
		CollectionID: c.CollectionID,
		Entry:        entry(Ours),
	}

	want := func(when string, workspaces int) {
		t.Helper()

		for _, table := range []string{"workspaces", "inventory", "collection_members"} {
			if n, countErr := c.Count(t.Context(), table); countErr != nil || n != workspaces {
				t.Errorf("%s: %d rows in %s, %v, want %d", when, n, table, countErr, workspaces)
			}
		}
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	died := false
	dying := c.Dying(func() {
		died = true

		stop()
	})

	_, err = dying.Change(ctx, d, c.Fence, []audit.Entry{entry(Ours)})
	if err == nil || !died {
		t.Fatalf("Change(of a server that stops) = %v with the stop %v, want an error after the unit", err, died)
	}

	want("after the stop", 0)

	if _, err = c.Store.Change(t.Context(), d, c.Fence, []audit.Entry{entry(Ours)}); err != nil {
		t.Fatalf("Change(again) = %v, want nil", err)
	}

	want("after the second run", 1)

	got, err := c.Store.Get(t.Context(), req.Ref)
	if err != nil || got.Unit.UnitID() == "" || got.Unit.UnitName() != workspace {
		t.Fatalf("Get() = %v, %v, want the unit %s", got.Unit, err, workspace)
	}
}
