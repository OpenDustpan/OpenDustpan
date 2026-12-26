package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type conflictPool struct {
	*pgxpool.Pool

	begin bool
	err   error
}

func (p conflictPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if p.begin {
		return nil, p.err
	}
	tx, err := p.Pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("begin snapshot: %w", err)
	}
	return conflictTx{Tx: tx, err: p.err}, nil
}

type conflictTx struct {
	pgx.Tx

	err error
}

func (tx conflictTx) QueryRow(context.Context, string, ...any) pgx.Row { return tx }
func (tx conflictTx) Scan(...any) error                                { return tx.err }

func TestStateAtConflictMapsUnavailable(t *testing.T) {
	t.Parallel()

	s := open(t, baseURL(t))
	ctx := t.Context()
	at := conformanceInstallTime()
	for _, code := range []string{"40P01", "40001"} {
		for _, begin := range []bool{true, false} {
			var fault pgconn.PgError
			fault.Code, fault.Message = code, "private driver detail"
			postgres.SetTransactionPoolForTest(s, conflictPool{Pool: postgres.Pool(s), begin: begin, err: &fault})
			_, stackErr := s.StateAt(ctx, "stk-example", at)
			_, workspaceErr := s.WorkspaceStateAt(ctx, "ws-example", at)
			for method, err := range map[string]error{"StateAt": stackErr, "WorkspaceStateAt": workspaceErr} {
				var driver *pgconn.PgError
				if !errors.Is(err, namespace.ErrUnavailable) || errors.As(err, &driver) ||
					strings.Contains(err.Error(), fault.Message) {
					t.Errorf("%s with %s (begin=%t): want unavailable without driver details", method, code, begin)
				}
			}
		}
	}
}

// readScript answers the reads of one snapshot by the name of the query: the
// query fail returns err, the queries of empty find no row, and each other
// query finds one row.
type readScript struct {
	fail  string
	empty []string
	err   error
}

type scriptPool struct {
	*pgxpool.Pool

	script readScript
}

func (p scriptPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("begin snapshot: %w", err)
	}

	return scriptTx{Tx: tx, script: p.script}, nil
}

type scriptTx struct {
	pgx.Tx

	script readScript
}

func (tx scriptTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	named := func(query string) bool { return strings.HasPrefix(sql, "-- name: "+query+" ") }

	switch {
	case named(tx.script.fail):
		return scriptRow{err: tx.script.err}
	case slices.ContainsFunc(tx.script.empty, named):
		return scriptRow{err: pgx.ErrNoRows}
	default:
		return scriptRow{err: nil}
	}
}

type scriptRow struct{ err error }

func (r scriptRow) Scan(...any) error { return r.err }

// TestStateAtEachReadMapsConflict proves that a conflict at each read of a past
// state answers ErrUnavailable with no driver text. The reads before the read
// that fails find their rows, so that each case stops at its own read.
//
// Mutation: remove readConflict from one read. Only the case of this read
// fails.
func TestStateAtEachReadMapsConflict(t *testing.T) {
	t.Parallel()

	s := open(t, baseURL(t))
	at := conformanceInstallTime()

	stackRead := func(ctx context.Context) error {
		_, err := s.StateAt(ctx, "stk-example", at)

		return err
	}
	workspaceRead := func(ctx context.Context) error {
		_, err := s.WorkspaceStateAt(ctx, "ws-example", at)

		return err
	}

	for _, tc := range []struct {
		fail  string
		empty []string
		read  func(context.Context) error
	}{
		{fail: "StackExistsByID", empty: nil, read: stackRead},
		{fail: "StateAtUpdate", empty: nil, read: stackRead},
		{fail: "RunningUpdateAt", empty: nil, read: stackRead},
		{fail: "FirstStateUpdateEnd", empty: []string{"StateAtUpdate"}, read: stackRead},
		{fail: "WorkspaceExistsByID", empty: nil, read: workspaceRead},
		{fail: "WorkspaceStateAt", empty: nil, read: workspaceRead},
		{fail: "FirstWorkspaceStateFinalize", empty: []string{"WorkspaceStateAt"}, read: workspaceRead},
	} {
		for _, code := range []string{"40P01", "40001"} {
			var fault pgconn.PgError

			fault.Code, fault.Message = code, "private driver detail"
			postgres.SetTransactionPoolForTest(s, scriptPool{
				Pool: postgres.Pool(s), script: readScript{fail: tc.fail, empty: tc.empty, err: &fault},
			})

			err := tc.read(t.Context())

			var driver *pgconn.PgError
			if !errors.Is(err, namespace.ErrUnavailable) || errors.As(err, &driver) ||
				strings.Contains(err.Error(), fault.Message) {
				t.Errorf("%s with %s = %v, want unavailable with no driver text", tc.fail, code, err)
			}
		}
	}
}
