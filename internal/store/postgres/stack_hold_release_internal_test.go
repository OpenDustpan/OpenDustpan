package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestPrepareStackRelease(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	ctx := t.Context()
	storetest.CheckStackRelease(t, storetest.StackReleaseFixture{
		Seed: func(stmt string, args ...any) { coExec(t, s, stmt, args...) },
		SecondWriter: func(stmt string) bool {
			_, err := s.pool.Exec(ctx, stmt)
			return isUniqueViolation(err)
		},
		Preflight: func(in *changehold.Release) (*changehold.StackRelease, error) {
			var out *changehold.StackRelease
			err := s.inSharedAppendTx(ctx, in.Fence, func(held auditlock.Tx) error {
				var err error
				out, err = prepareStackRelease(ctx, held, in)
				return err
			})
			return out, err
		},
	})
}

// TestPrepareStackReleaseNeedsItsNamespace refuses the lock of another
// namespace before reading the stack, even with a valid target.
func TestPrepareStackReleaseNeedsItsNamespace(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	other := fx.MakeNamespace(t, "other")
	unit, err := identity.UnitObject(stack.InventoryTool, "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	var in changehold.Release
	in.Unit = unit.WithUnitID("stk-a")
	in.Fence = namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	err = fx.inSharedAppendTx(t.Context(), other, func(held auditlock.Tx) error {
		_, prepareErr := prepareStackRelease(t.Context(), held, &in)

		return prepareErr
	})
	if !errors.Is(err, auditlock.ErrNotLocked) {
		t.Fatalf("release with another lock = %v, want ErrNotLocked", err)
	}
}
