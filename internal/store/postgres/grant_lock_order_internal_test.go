package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// subjectEndAt is the time of each end of a subject in these tests.
func subjectEndAt() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() }

// subjectEnd is one write that ends a subject and its grants.
type subjectEnd struct {
	run  func(ctx context.Context, s *Store) error
	name string
	kind access.SubjectKind
	// row reads the row of the subject with a lock and no wait.
	row string
}

// subjectEnds returns each write in the scope @server that ends the subject
// prn-sub-1 and its grants.
func subjectEnds() []subjectEnd {
	const (
		id           = "prn-sub-1"
		principalRow = "SELECT id FROM principals WHERE id = 'prn-sub-1' FOR SHARE NOWAIT"
	)

	at := subjectEndAt()

	return []subjectEnd{
		{
			name: "delete of a group", kind: access.SubjectGroup,
			row: "SELECT id FROM principal_groups WHERE id = 'prn-sub-1' FOR SHARE NOWAIT",
			run: func(ctx context.Context, s *Store) error {
				return s.DeleteGroup(ctx, id, storetest.ServerChange(at, "group:"+id))
			},
		},
		{
			name: "delete of a principal", kind: access.SubjectPrincipal, row: principalRow,
			run: func(ctx context.Context, s *Store) error {
				return s.DeletePrincipal(ctx, id, storetest.ServerChange(at, principal.Ref(id)))
			},
		},
		{
			name: "expiry of a temporary administrator", kind: access.SubjectPrincipal, row: principalRow,
			run: func(ctx context.Context, s *Store) error {
				return s.ExpireTempAdmin(ctx, id, storetest.ServerChange(at, tempadmin.Ref(id)))
			},
		},
		{
			name: "delete of a break-glass account", kind: access.SubjectPrincipal, row: principalRow,
			run: func(ctx context.Context, s *Store) error {
				const actor = principal.NoticeActorBootstrap

				n, err := principal.BreakGlassDeleteNotice(id, actor, actor, at)
				if err != nil {
					return err
				}

				return s.DeleteBreakGlassWithNotice(ctx, id, storetest.ServerChange(at, principal.Ref(id)), n)
			},
		},
	}
}

// seedSubjectEnd makes the subject prn-sub-1 of end with n expired grants on acme and
// n on beta.
func seedSubjectEnd(t *testing.T, s *Store, end subjectEnd, n int) {
	t.Helper()

	const groupSQL = `INSERT INTO principal_groups (id, name, name_key, description, source, created_at_ms, updated_at_ms)
VALUES ('prn-sub-1', 'sub', 'sub', '', 'local', 1, 1)`

	if end.kind == access.SubjectGroup {
		coExec(t, s, groupSQL)
	} else {
		// The second account keeps a way in when the test ends a break-glass account.
		for _, id := range []string{"prn-sub-1", "prn-sub-2"} {
			p := principal.Principal{
				CreatedAt: time.UnixMilli(1).UTC(), UpdatedAt: time.UnixMilli(1).UTC(), DisabledAt: time.Time{}, ID: id,
				Subject: "local:" + id, DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceLocal,
				Namespace: "", GroupCount: 0, BreakGlass: false,
			}
			e := storetest.ServerChange(p.CreatedAt, principal.Ref(id))
			if err := s.CreatePrincipal(t.Context(), p, e); err != nil {
				t.Fatalf("CreatePrincipal = %v", err)
			}
		}
	}

	switch end.name {
	case "expiry of a temporary administrator":
		coExec(t, s, `INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
VALUES ('prn-sub-1', 'local:prn-sub-1', 2, 1, 'admin', 'outage')`)
	case "delete of a break-glass account":
		coExec(t, s, `UPDATE principals SET break_glass = true WHERE id IN ('prn-sub-1', 'prn-sub-2')`)
	default:
	}

	for _, ns := range []string{"acme", "beta"} {
		coExec(t, s, `INSERT INTO grants
(id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, created_at_ms, expires_at_ms)
SELECT 'grt-' || $1::text || '-' || i, $2::text || ':prn-sub-1', $2::text, 'prn-sub-1', 'role-' || i, $1::text, $1::text,
  'namespace', $1::text, 1, 2
FROM generate_series(1, $3::int) AS i`, ns, string(end.kind), n)
	}
}

// waitForWaiter waits until another session waits for a lock of tx. It fails when
// done has an answer first.
func waitForWaiter(t *testing.T, tx pgx.Tx, done <-chan error) {
	t.Helper()

	for {
		if _, err := tx.Exec(t.Context(), `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatalf("clear the activity snapshot: %v", err)
		}

		var waiting int

		err := tx.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))`).Scan(&waiting)
		if err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}

		if waiting > 0 {
			return
		}

		select {
		case err := <-done:
			t.Fatalf("the write did not wait for the namespace: it returned %v", err)
		default:
		}
	}
}

// TestEndOfASubjectLocksTheNamespacesFirst holds a namespace, as the end of expired
// grants and a token exchange do. The end of a subject with a grant there waits. While
// it waits, the holder can lock the row of the subject and its grants, so the two
// cannot deadlock.
func TestEndOfASubjectLocksTheNamespacesFirst(t *testing.T) {
	t.Parallel()

	for _, end := range subjectEnds() {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()

			checkNamespacesFirst(t, end)
		})
	}
}

// checkNamespacesFirst runs end while another transaction holds the namespace beta.
func checkNamespacesFirst(t *testing.T, end subjectEnd) {
	t.Helper()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	fx.MakeNamespace(t, "acme")
	held := fx.MakeNamespace(t, "beta")
	seedSubjectEnd(t, fx.Store, end, 2)

	tx, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	if _, err = auditlock.Fence(t.Context(), db.New(tx), held); err != nil {
		t.Fatalf("lock the namespace: %v", err)
	}

	done := make(chan error, 1)

	go func() { done <- end.run(t.Context(), fx.Store) }()

	waitForWaiter(t, tx, done)

	for _, lock := range []string{
		end.row, "SELECT id FROM grants WHERE subject_id = 'prn-sub-1' FOR UPDATE NOWAIT",
	} {
		if _, err = tx.Exec(t.Context(), lock); err != nil {
			t.Fatalf("%s next to the waiting write = %v, want the lock", lock, err)
		}
	}

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err = <-done; err != nil {
		t.Fatalf("%s = %v", end.name, err)
	}

	checkGrantEnds(t, fx.Store, 2)
}

// checkGrantEnds checks that acme and beta have one audit entry for each of n grants.
func checkGrantEnds(t *testing.T, s *Store, n int) {
	t.Helper()

	for _, ns := range []namespace.Name{"acme", "beta"} {
		if got := len(changeOrderEntries(t, s, ns)); got != n {
			t.Errorf("audit entries of %s = %d, want one for each of %d grants", ns, got, n)
		}
	}
}

// TestEndOfASubjectNextToTheSweep ends a subject with 300 expired grants in each of
// two namespaces while the sweep ends the same grants. No write fails, and each
// grant has one audit entry.
func TestEndOfASubjectNextToTheSweep(t *testing.T) {
	t.Parallel()

	const grants, limit = 300, 100

	for _, end := range subjectEnds() {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()

			fx := newChangeOrderFixture(openChangeOrderStore(t))
			fences := []namespace.Fence{fx.MakeNamespace(t, "acme"), fx.MakeNamespace(t, "beta")}
			seedSubjectEnd(t, fx.Store, end, grants)

			writes := make([]func(ctx context.Context) error, 0, 1+len(fences))
			writes = append(writes, func(ctx context.Context) error { return end.run(ctx, fx.Store) })

			for _, fence := range fences {
				e := coEntry(string(identity.ActionServerExpireGrants))[0]
				e.Namespace = fence.Namespace

				writes = append(
					writes,
					func(ctx context.Context) error { return sweep(ctx, fx.Store, fence, limit, e) },
				)
			}

			if err := runAtOnce(t, writes); err != nil {
				t.Fatalf("%s next to the sweep: %v", end.name, err)
			}

			checkGrantEnds(t, fx.Store, grants)
		})
	}
}

// sweep ends the expired grants of the namespace of fence, limit at a time.
func sweep(ctx context.Context, s *Store, fence namespace.Fence, limit int, e audit.Entry) error {
	for {
		ids, err := s.ExpireGrants(ctx, fence, subjectEndAt(), limit, e)
		if err != nil {
			return fmt.Errorf("sweep of %s: %w", fence.Namespace, err)
		}

		if len(ids) == 0 {
			return nil
		}
	}
}

// TestRevokeOfASubjectNeedsTheLocks ends the grants of a subject with no lock of
// their namespace. The end is refused, so a caller that forgets the locks fails.
func TestRevokeOfASubjectNeedsTheLocks(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	fx.MakeNamespace(t, "acme")
	fx.MakeNamespace(t, "beta")

	end := subjectEnds()[0]
	seedSubjectEnd(t, fx.Store, end, 1)

	err := fx.inTx(t.Context(), func(q *db.Queries) error {
		none := subjectGrantLocks{byNamespace: nil, subject: access.Subject{Kind: end.kind, ID: "prn-sub-1"}}

		return revokeGrantsOf(t.Context(), q, none, storetest.ServerChange(subjectEndAt(), "group:prn-sub-1"))
	})
	if !errors.Is(err, auditlock.ErrNotLocked) {
		t.Fatalf("revokeGrantsOf with no lock = %v, want auditlock.ErrNotLocked", err)
	}
}
