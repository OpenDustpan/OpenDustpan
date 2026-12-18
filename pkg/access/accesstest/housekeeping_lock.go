package accesstest

import (
	"context"
	"sync"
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

// rowRaceResult checks the result err of the namespace creation that raced
// a principal change. serverCount is the number of server audit entries
// before the creation.
type rowRaceResult func(t *testing.T, s integrityStore, grants []access.Grant, serverCount int, err error)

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
			test: testHousekeepingRowRace(
				"UPDATE principals SET subject = 'hostile' WHERE id = "+id, wantIntegrityRefusal,
			),
		},
		{
			name: "a namespace creation waits for a delete of a housekeeping principal",
			test: testHousekeepingRowRace(
				"UPDATE principals SET deleted_at_ms = 1 WHERE id = "+id, wantIntegrityRefusal,
			),
		},
		{
			name: "a namespace creation waits for a no-op update of a housekeeping principal",
			test: testHousekeepingRowRace(
				"UPDATE principals SET subject = subject WHERE id = "+id, wantNamespaceCreated,
			),
		},
	}
}

// testHousekeepingRowRace holds query on handle b, starts a namespace
// creation on handle a, checks that the creation waits for the
// transaction of b, commits it, and checks the result of the creation
// with want.
func testHousekeepingRowRace(query string, want rowRaceResult) func(t *testing.T, a, b access.Store) {
	return func(t *testing.T, a, b access.Store) {
		t.Helper()

		ia, okA := a.(integrityStore)
		hb, okB := b.(rowHolder)

		if !okA || !okB {
			t.Skip("store has no test access to principal rows")
		}

		before, err := ia.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatal(err)
		}

		commit := holdRow(t, hb, query)
		ns := newNamespace("acme")
		grants := housekeepingNamespaceGrants(ns)
		d := newNamespaceDefault(ns.Name)
		done := make(chan error, 1)

		go func() { done <- ia.CreateNamespaceWithGrants(t.Context(), ns, grants, d, d.Entry) }()

		// A create that does not wait for the row ends in a few
		// milliseconds. One that waits stays blocked until the commit.
		select {
		case raceErr := <-done:
			t.Errorf("create did not wait for the principal lock (err = %v)", raceErr)
			done <- raceErr
		case <-time.After(waitWindow):
		}

		if commitErr := commit(); commitErr != nil {
			t.Fatalf("commit the principal change: %v", commitErr)
		}

		want(t, ia, grants, len(before.Entries), awaitRace(t, done))
	}
}

// holdRow runs query on s in a transaction that stays open, and returns
// the function that commits it. A test that ends before the commit commits
// in its cleanup, so that no transaction stays open.
func holdRow(t *testing.T, s rowHolder, query string) func() error {
	t.Helper()

	commit, err := s.HoldForTest(t.Context(), query)
	if err != nil {
		t.Fatalf("hold the principal row: %v", err)
	}

	var once sync.Once

	var commitErr error

	run := func() error {
		once.Do(func() { commitErr = commit() })

		return commitErr
	}

	t.Cleanup(func() {
		if err := run(); err != nil {
			t.Logf("commit in cleanup: %v", err)
		}
	})

	return run
}

// wantNamespaceCreated checks that the creation succeeded and stored each
// grant.
func wantNamespaceCreated(t *testing.T, s integrityStore, grants []access.Grant, _ int, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("create after a no-op principal change: %v", err)
	}

	for i := range grants {
		if _, getErr := s.GetGrant(t.Context(), grants[i].ID); getErr != nil {
			t.Fatalf("grant %s after create: %v", grants[i].ID, getErr)
		}
	}
}
