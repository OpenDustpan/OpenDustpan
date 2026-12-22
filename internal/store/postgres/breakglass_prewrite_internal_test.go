package postgres

// This file tests the check that runs before the conditional disable and the
// conditional delete of a principal. The conditional write refuses the last
// enabled break-glass account too, so a test through the store cannot tell
// the two layers apart. Here the transactions of the store send the write
// without its break-glass condition. Only the check before the write can then
// refuse the change, so each test fails when that check is removed.

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// unconditionalDisableSQL is the disable of a principal with no break-glass
// condition. It takes the arguments of the DisablePrincipal statement.
const unconditionalDisableSQL = `UPDATE principals SET disabled_at_ms = $1::bigint,
  updated_at_ms = $1::bigint
WHERE principals.id = $2 AND principals.deleted_at_ms IS NULL AND principals.disabled_at_ms IS NULL`

// unconditionalDeleteSQL is the end of a principal with no break-glass
// condition. It takes the arguments of the DeletePrincipal statement.
const unconditionalDeleteSQL = `UPDATE principals SET deleted_at_ms = $1
WHERE principals.id = $2 AND principals.namespace_id IS NOT DISTINCT FROM (CASE WHEN $3::text = '' THEN NULL
  ELSE COALESCE((SELECT pn.id FROM namespaces pn WHERE pn.name = $3::text), '') END) AND num_nulls(principals.deleted_at_ms) = 1`

// unconditionalWritePool opens the real transactions of inner and wraps each
// one in an unconditionalWriteTx.
type unconditionalWritePool struct {
	inner  txBeginner
	writes *atomic.Int64
}

// Begin opens a real transaction with the replaced writes.
func (p unconditionalWritePool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.inner.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}

	return unconditionalWriteTx{Tx: tx, writes: p.writes}, nil
}

// BeginTx opens a real transaction of opts with the replaced writes.
func (p unconditionalWritePool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.inner.BeginTx(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}

	return unconditionalWriteTx{Tx: tx, writes: p.writes}, nil
}

// unconditionalWriteTx is a real transaction that sends the DisablePrincipal
// and the DeletePrincipal statements without their break-glass condition,
// and each other statement as it is. It counts the writes that it replaced.
type unconditionalWriteTx struct {
	pgx.Tx

	writes *atomic.Int64
}

// Exec replaces the conditional disable and the conditional delete.
func (t unconditionalWriteTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch statementName(sql) {
	case "DisablePrincipal":
		t.writes.Add(1)

		sql = unconditionalDisableSQL
	case "DeletePrincipal":
		t.writes.Add(1)

		sql = unconditionalDeleteSQL
	default:
	}

	tag, err := t.Tx.Exec(ctx, sql, args...)
	if err != nil {
		return tag, fmt.Errorf("exec: %w", err)
	}

	return tag, nil
}

// skipBreakGlassCondition makes each transaction that s opens after the call
// send the disable and the delete of a principal without their break-glass
// condition. It returns the count of the replaced writes.
func skipBreakGlassCondition(t *testing.T, s *Store) *atomic.Int64 {
	t.Helper()

	writes := new(atomic.Int64)
	inner := s.txs.pool
	s.txs.pool = unconditionalWritePool{inner: inner, writes: writes}

	t.Cleanup(func() { s.txs.pool = inner })

	return writes
}

// preWriteEnd is one end of a principal that runs the check before the write.
type preWriteEnd struct {
	name string
	ns   namespace.Name
	end  func(ctx context.Context, s *Store, id string, team namespace.Namespace) error
}

// preWriteEnds returns the disable and the two deletes of a principal.
func preWriteEnds() []preWriteEnd {
	at := time.UnixMilli(1_700_003_600_000).UTC()

	return []preWriteEnd{
		{
			name: "disable of the installation account",
			ns:   "",
			end: func(ctx context.Context, s *Store, id string, _ namespace.Namespace) error {
				const actor = principal.NoticeActorBootstrap
				n, err := principal.BreakGlassDisableNotice(id, actor, actor, at)
				if err != nil {
					return err
				}
				return s.DisableBreakGlassWithNotice(ctx, id, storetest.ServerChange(at, principal.Ref(id)), n)
			},
		},
		{
			name: "delete of the installation account",
			ns:   "",
			end: func(ctx context.Context, s *Store, id string, _ namespace.Namespace) error {
				const actor = principal.NoticeActorBootstrap
				n, err := principal.BreakGlassDeleteNotice(id, actor, actor, at)
				if err != nil {
					return err
				}
				return s.DeleteBreakGlassWithNotice(ctx, id, storetest.ServerChange(at, principal.Ref(id)), n)
			},
		},
		{
			name: "delete of the namespace account",
			ns:   "prewrite-team",
			end: func(ctx context.Context, s *Store, id string, team namespace.Namespace) error {
				change := storetest.ServerChange(at, principal.Ref(id))
				change.Namespace = team.Name

				const actor = principal.NoticeActorBootstrap
				n, err := principal.BreakGlassDeleteNotice(id, actor, actor, at)
				if err != nil {
					return err
				}

				return s.DeleteNamespaceBreakGlassWithNotice(ctx, id, team.Fence(), change, n)
			},
		},
	}
}

// TestPreWriteRefusesLastBreakGlass proves that the check before the write
// refuses the disable and the delete of the last enabled break-glass account
// alone. The store runs the write without its break-glass condition, so
// without the check the account is disabled or ended. With the check, the
// call returns ErrNoWorkingBreakGlass, no write runs, and the account stays
// enabled.
func TestPreWriteRefusesLastBreakGlass(t *testing.T) {
	t.Parallel()

	for _, tc := range preWriteEnds() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openAt(t, membershipURL(t), "")
			id, team := seedPreWriteBreakGlass(t, s, tc.ns)
			writes := skipBreakGlassCondition(t, s)

			err := tc.end(t.Context(), s, id, team)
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

	const at = int64(1_700_003_600_000)

	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, q *db.Queries, id string) (int64, error)
	}{
		{
			name: "disable",
			write: func(ctx context.Context, q *db.Queries, id string) (int64, error) {
				return q.DisablePrincipal(ctx, db.DisablePrincipalParams{DisabledAtMs: at, ID: id})
			},
		},
		{
			name: "delete",
			write: func(ctx context.Context, q *db.Queries, id string) (int64, error) {
				return q.DeletePrincipal(ctx, db.DeletePrincipalParams{
					DeletedAtMs: pgtype.Int8{Int64: at, Valid: true}, ID: id, Namespace: "",
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openAt(t, membershipURL(t), "")
			id, _ := seedPreWriteBreakGlass(t, s, "")
			writes := skipBreakGlassCondition(t, s)

			tx, err := s.txs.pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the transaction: %v", err)
			}

			defer func() {
				if rbErr := tx.Rollback(context.WithoutCancel(t.Context())); rbErr != nil {
					t.Errorf("roll back the transaction: %v", rbErr)
				}
			}()

			n, err := tc.write(t.Context(), db.New(tx), id)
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
// the installation) and returns its ID and its namespace (the zero namespace
// for the installation). The person is the last enabled break-glass account
// of its scope. It holds no grant, so the check of the last site
// administrator does not refuse its end.
func seedPreWriteBreakGlass(t *testing.T, s *Store, ns namespace.Name) (string, namespace.Namespace) {
	t.Helper()

	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()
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

	var team namespace.Namespace

	if ns == "" {
		if err := s.CreatePrincipal(ctx, p, change); err != nil {
			t.Fatalf("create the break-glass account: %v", err)
		}

		return id, team
	}

	team = namespace.Namespace{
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

	return id, team
}

// checkPreWriteEnabled checks that the principal id is not ended and not
// disabled. It reads the row directly, so it does not depend on the scope of
// a read port.
func checkPreWriteEnabled(t *testing.T, s *Store, id string) {
	t.Helper()

	var deleted, disabled pgtype.Int8

	err := s.pool.QueryRow(t.Context(),
		`SELECT deleted_at_ms, disabled_at_ms FROM principals WHERE id = $1`, id).Scan(&deleted, &disabled)
	if err != nil {
		t.Fatalf("read the break-glass account: %v", err)
	}

	if deleted.Valid || disabled.Valid {
		t.Fatalf("break-glass account after the refusal: deleted %v, disabled %v; want it enabled",
			deleted, disabled)
	}
}
