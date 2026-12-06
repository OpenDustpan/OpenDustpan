package sqlite

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestUnchangedDisableReadIsScoped runs the conformance case of the read
// after a disable that changed no row. The check before the write refuses
// the last enabled break-glass account alone, so the case calls the read
// directly.
func TestUnchangedDisableReadIsScoped(t *testing.T) {
	t.Parallel()

	s := openBreakGlassStore(t)

	principaltest.UnchangedDisableReadIsScoped(t, s, func(ctx context.Context, id string) error {
		return explainUnchangedDisable(ctx, db.New(s.conn), id)
	})
}
