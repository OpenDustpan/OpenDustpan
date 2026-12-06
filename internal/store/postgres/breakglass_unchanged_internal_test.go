package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestUnchangedDisableReadIsScoped runs the conformance case of the read
// after a disable that changed no row. The check before the write refuses
// the last enabled break-glass account alone, so the case calls the read
// directly, in a transaction that rolls back.
func TestUnchangedDisableReadIsScoped(t *testing.T) {
	t.Parallel()

	s := openAt(t, membershipURL(t), "")

	principaltest.UnchangedDisableReadIsScoped(t, s, func(ctx context.Context, id string) (err error) {
		tx, beginErr := s.txs.pool.Begin(ctx)
		if beginErr != nil {
			return fmt.Errorf("begin the transaction: %w", beginErr)
		}

		defer func() {
			if rbErr := tx.Rollback(context.WithoutCancel(ctx)); rbErr != nil {
				err = errors.Join(err, fmt.Errorf("roll back the transaction: %w", rbErr))
			}
		}()

		return explainUnchangedDisable(ctx, db.New(tx), id)
	})
}
