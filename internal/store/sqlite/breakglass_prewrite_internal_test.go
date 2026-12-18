package sqlite

// This file tests the check that runs before the conditional disable and the
// conditional delete of a principal. The conditional write refuses the last
// enabled break-glass account too, so a test through the store cannot tell
// the two layers apart. Here the write goes through a wrapper that replaces
// the conditional statement with one that has no break-glass condition. Only
// the check before the write can then refuse the change, so each test fails
// when that check is removed.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// unconditionalDisableSQL is the disable of a principal with no break-glass
// condition. It takes the arguments of the DisablePrincipal statement.
const unconditionalDisableSQL = `UPDATE principals SET disabled_at_ms = CAST(?1 AS INTEGER),
  updated_at_ms = CAST(?1 AS INTEGER)
WHERE principals.id = ?2 AND principals.deleted_at_ms IS NULL AND principals.disabled_at_ms IS NULL`

// unconditionalDeleteSQL is the end of a principal with no break-glass
// condition. It takes the arguments of the DeletePrincipal statement.
const unconditionalDeleteSQL = `UPDATE principals SET deleted_at_ms = ?1
WHERE principals.id = ?2 AND principals.namespace_id IS (CASE WHEN CAST(?3 AS TEXT) = '' THEN NULL
  ELSE COALESCE((SELECT pn.id FROM namespaces pn WHERE pn.name = ?3), '') END) AND principals.deleted_at_ms IS NULL`

// unconditionalWriteDB sends the DisablePrincipal and the DeletePrincipal
// statements without their break-glass condition, and each other statement
// as it is. It counts the writes that it replaced.
type unconditionalWriteDB struct {
	db.DBTX

	writes *atomic.Int64
}

// ExecContext replaces the conditional disable and the conditional delete.
func (u unconditionalWriteDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	switch {
	case strings.HasPrefix(query, "-- name: DisablePrincipal :"):
		u.writes.Add(1)

		query = unconditionalDisableSQL
	case strings.HasPrefix(query, "-- name: DeletePrincipal :"):
		u.writes.Add(1)

		query = unconditionalDeleteSQL
	default:
	}

	res, err := u.DBTX.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("exec: %w", err)
	}

	return res, nil
}

// preWriteEnd is one end of a principal that runs the check before the write.
type preWriteEnd struct {
	name string
	ns   namespace.Name
	end  func(ctx context.Context, q *db.Queries, id string, at int64) error
}

// preWriteEnds returns the disable and the two deletes of a principal.
func preWriteEnds() []preWriteEnd {
	return []preWriteEnd{
		{
			name: "disable of the installation account",
			ns:   "",
			end:  disablePrincipalRow,
		},
		{
			name: "delete of the installation account",
			ns:   "",
			end: func(ctx context.Context, q *db.Queries, id string, at int64) error {
				_, err := endInstallationPrincipal(ctx, q, id, at)

				return err
			},
		},
		{
			name: "delete of the namespace account",
			ns:   "prewrite-team",
			end: func(ctx context.Context, q *db.Queries, id string, at int64) error {
				_, err := endPrincipal(ctx, q, id, "prewrite-team", at)

				return err
			},
		},
	}
}

// TestPreWriteRefusesLastBreakGlass proves that the check before the write
// refuses the disable and the delete of the last enabled break-glass account
// alone. The write runs without its break-glass condition, so without the
// check the account is disabled or ended. With the check, the call returns
// ErrNoWorkingBreakGlass, no write runs, and the account stays enabled.
func TestPreWriteRefusesLastBreakGlass(t *testing.T) {
	t.Parallel()

	for _, tc := range preWriteEnds() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openBreakGlassStore(t)
			id := seedPreWriteBreakGlass(t, s, tc.ns)

			var writes atomic.Int64

			q := db.New(unconditionalWriteDB{DBTX: s.conn, writes: &writes})

			err := tc.end(t.Context(), q, id, breakGlassTestTime().Add(time.Hour).UnixMilli())
			if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
				t.Fatalf("%s = %v, want an error that matches %v", tc.name, err, principal.ErrNoWorkingBreakGlass)
			}

			if n := writes.Load(); n != 0 {
				t.Fatalf("writes after the refusal = %d, want 0", n)
			}

			checkPreWriteEnabled(t, s, id)
		})
	}
}

// TestPreWriteWrapperSkipsTheCondition proves that the wrapper of the test
// above removes the break-glass condition: the replaced disable and delete
// change the row of the last enabled break-glass account. Without this, the
// test above could pass on the conditional write alone.
func TestPreWriteWrapperSkipsTheCondition(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, q *db.Queries, id string, at int64) (int64, error)
	}{
		{
			name: "disable",
			write: func(ctx context.Context, q *db.Queries, id string, at int64) (int64, error) {
				return q.DisablePrincipal(ctx, db.DisablePrincipalParams{DisabledAtMs: at, ID: id})
			},
		},
		{
			name: "delete",
			write: func(ctx context.Context, q *db.Queries, id string, at int64) (int64, error) {
				return q.DeletePrincipal(ctx, db.DeletePrincipalParams{
					DeletedAtMs: sql.NullInt64{Int64: at, Valid: true}, ID: id, Namespace: "",
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openBreakGlassStore(t)
			id := seedPreWriteBreakGlass(t, s, "")

			var writes atomic.Int64

			q := db.New(unconditionalWriteDB{DBTX: s.conn, writes: &writes})

			n, err := tc.write(t.Context(), q, id, breakGlassTestTime().Add(time.Hour).UnixMilli())
			if err != nil || n != 1 {
				t.Fatalf("replaced %s of the last account = %d, %v; want 1 row", tc.name, n, err)
			}

			if got := writes.Load(); got != 1 {
				t.Fatalf("replaced writes = %d, want 1", got)
			}
		})
	}
}

// seedPreWriteBreakGlass stores one enabled break-glass person of ns ("" for
// the installation) and returns its ID. The person is the last enabled
// break-glass account of its scope. It holds no grant, so the check of the
// last site administrator does not refuse its end.
func seedPreWriteBreakGlass(t *testing.T, s *Store, ns namespace.Name) string {
	t.Helper()

	ctx := t.Context()
	at := breakGlassTestTime()
	id := "prn-prewrite-installation"
	if ns != "" {
		id = "prn-prewrite-" + ns.String()
	}

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: id, Subject: id + "@example.com", DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: true,
	}

	change := storetest.ServerChange(at, principal.Ref(id))

	if ns == "" {
		if err := s.CreatePrincipal(ctx, p, change); err != nil {
			t.Fatalf("create the break-glass account: %v", err)
		}

		return id
	}

	team := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: ns, PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(ctx, team); err != nil {
		t.Fatalf("create namespace %q: %v", ns, err)
	}

	change.Namespace = ns

	if err := s.CreateNamespacePrincipal(ctx, p, team.Fence(), change); err != nil {
		t.Fatalf("create the break-glass account of %q: %v", ns, err)
	}

	return id
}

// checkPreWriteEnabled checks that the principal id is not ended and not
// disabled. It reads the row directly, so it does not depend on the scope of
// a read port.
func checkPreWriteEnabled(t *testing.T, s *Store, id string) {
	t.Helper()

	var deleted, disabled sql.NullInt64

	err := s.conn.QueryRowContext(t.Context(),
		`SELECT deleted_at_ms, disabled_at_ms FROM principals WHERE id = ?`, id).Scan(&deleted, &disabled)
	if err != nil {
		t.Fatalf("read the break-glass account: %v", err)
	}

	if deleted.Valid || disabled.Valid {
		t.Fatalf("break-glass account after the refusal: deleted %v, disabled %v; want it enabled",
			deleted, disabled)
	}
}
