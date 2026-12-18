package postgres_test

import (
	"context"
	"errors"
	"fmt"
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
