package gatestore

import (
	"context"
	"fmt"
	"maps"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// accessLimits implements gate.CheckedObjects for the access limits.
type accessLimits struct {
	*Objects[gate.AccessLimit]
}

var _ gate.CheckedObjects[gate.AccessLimit] = (*accessLimits)(nil)

// PutChecked implements gate.CheckedObjects. The transaction of each write of a
// limit takes the write lock of the installation before it reads, so the set
// that it compares cannot change before the commit.
func (a *accessLimits) PutChecked(
	ctx context.Context, l gate.AccessLimit, read gate.CheckedWrite, fence namespace.Fence, e audit.Entry,
) (int64, error) {
	before := func(tx Tx) error { return a.requireChecked(ctx, tx, l.Ref(), read.Others) }

	return a.store(ctx, putOf[gate.AccessLimit]{obj: l, prev: read.Prev, read: nil, before: before}, fence, e)
}

// limitKey names a stored limit in a comparison.
type limitKey struct {
	scope string
	id    gate.ID
}

// requireChecked returns gate.ErrConflict when the limits of the installation
// and of the scope of ref, without ref itself, are not the ones of checked.
func (a *accessLimits) requireChecked(
	ctx context.Context, tx Tx, ref gate.ObjectRef, checked []gate.ObjectRef,
) error {
	want := make(map[limitKey]int64, len(checked))
	for i := range checked {
		want[limitKey{scope: checked[i].Scope.Key(), id: checked[i].ID}] = checked[i].Version
	}

	stored, err := a.storedVersions(ctx, tx, ref)
	if err != nil {
		return err
	}

	if !maps.Equal(want, stored) {
		return fmt.Errorf(
			"%w: another access limit changed during the save of %s/%s: try again",
			gate.ErrConflict, ref.Scope, ref.ID,
		)
	}

	return nil
}

// storedVersions returns the version of each limit of the installation and of
// the scope of ref, without ref itself.
func (a *accessLimits) storedVersions(
	ctx context.Context, tx Tx, ref gate.ObjectRef,
) (map[limitKey]int64, error) {
	scopes := []gate.Scope{gate.InstallationScope()}
	if ref.Scope.Level() != gate.LevelInstallation {
		scopes = append(scopes, ref.Scope)
	}

	out := map[limitKey]int64{}

	for _, scope := range scopes {
		rows, err := tx.List(ctx, scope, a.codec.kind)
		if err != nil {
			return nil, err
		}

		for i := range rows {
			out[limitKey{scope: scope.Key(), id: gate.ID(rows[i].ID)}] = rows[i].Version
		}
	}

	delete(out, limitKey{scope: ref.Scope.Key(), id: ref.ID})

	return out, nil
}
