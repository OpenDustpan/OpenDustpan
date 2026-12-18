package accesstest

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
)

// rowHolder is a store that can hold a write on a principal row in an open
// transaction, as a second server that changes the row does.
type rowHolder interface {
	// HoldForTest begins a transaction, runs query in it and returns the
	// function that commits it. The transaction holds its row locks (on
	// SQLite, the write lock of the database) until that function runs.
	HoldForTest(ctx context.Context, query string) (func() error, error)
}

// housekeepingLockCases returns the cases where a change of the
// housekeeping principal row that is not committed races a namespace
// creation: the creation waits for the change and checks the row that the
// change commits.
func housekeepingLockCases() []struct {
	test func(t *testing.T, a, b access.Store)
	name string
} {
	const id = "'prn-housekeeping-saved-view-cleanup'"

	return []struct {
		test func(t *testing.T, a, b access.Store)
		name string
	}{
		{
			name: "a namespace creation waits for a subject change of a housekeeping principal",
			test: testHousekeepingRowRace("UPDATE principals SET subject = 'hostile' WHERE id = "+id, true),
		},
		{
			name: "a namespace creation waits for a delete of a housekeeping principal",
			test: testHousekeepingRowRace("UPDATE principals SET deleted_at_ms = 1 WHERE id = "+id, true),
		},
		{
			name: "a namespace creation waits for a no-op update of a housekeeping principal",
			test: testHousekeepingRowRace("UPDATE principals SET subject = subject WHERE id = "+id, false),
		},
	}
}

// testHousekeepingRowRace holds query on handle b, starts a namespace
// creation on handle a, checks that the creation waits for the
// transaction of b, and commits it. The creation then fails with
// access.ErrInvalid and writes nothing when refused is true, and succeeds
// when it is false.
func testHousekeepingRowRace(query string, refused bool) func(t *testing.T, a, b access.Store) {
	return func(t *testing.T, a, b access.Store) {
		t.Helper()

		ia, okA := a.(integrityStore)
		hb, okB := b.(rowHolder)

		if !okA || !okB {
			t.Skip("store has no test access to principal rows")
		}

		ctx := t.Context()

		before, err := ia.List(ctx, audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatal(err)
		}

		commit, err := hb.HoldForTest(ctx, query)
		if err != nil {
			t.Fatalf("hold the principal row: %v", err)
		}

		committed := false

		t.Cleanup(func() {
			if !committed {
				_ = commit()
			}
		})

		ns := newNamespace("acme")
		grants := housekeepingNamespaceGrants(ns)
		d := newNamespaceDefault(ns.Name)
		done := make(chan error, 1)

		go func() { done <- ia.CreateNamespaceWithGrants(ctx, ns, grants, d, d.Entry) }()

		// A create that does not wait for the row ends in a few
		// milliseconds. One that waits stays blocked until the commit.
		select {
		case err := <-done:
			t.Errorf("create did not wait for the principal lock (err = %v)", err)
			done <- err
		case <-time.After(waitWindow):
		}

		committed = true

		if err := commit(); err != nil {
			t.Fatalf("commit the principal change: %v", err)
		}

		err = awaitRace(t, done)

		if refused {
			wantIntegrityRefusal(t, ia, grants, len(before.Entries), err)

			return
		}

		if err != nil {
			t.Fatalf("create after a no-op principal change: %v", err)
		}

		for i := range grants {
			if _, getErr := ia.GetGrant(ctx, grants[i].ID); getErr != nil {
				t.Fatalf("grant %s after create: %v", grants[i].ID, getErr)
			}
		}
	}
}
