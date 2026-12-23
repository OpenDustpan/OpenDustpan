package gatestore

import (
	"context"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// SameRevision reports whether the gate configuration that holds for unit in
// tx has the revision want. It reads the collection of the unit and the
// configuration in tx, so a write of the caller in tx commits only with the
// configuration that its check read. An empty want is never the same.
func SameRevision(ctx context.Context, tx Tx, unit identity.Object, want string) (bool, error) {
	scope, err := gate.UnitScope(unit.Namespace(), unit.Tool(), unit.UnitName())
	if err != nil {
		return false, err
	}

	chain, err := widerScopes(ctx, tx, scope)
	if err != nil {
		return false, err
	}

	chain = append(chain, scope)

	var (
		cfg  gate.Config
		coll collection.Name
	)

	for _, s := range chain {
		if s.Level() == gate.LevelCollection {
			coll = collection.Name(s.Collection())
		}
	}

	if readErr := readScopes(ctx, tx, chain, &cfg); readErr != nil {
		return false, readErr
	}

	rev, err := gate.RevisionOf(coll, cfg)
	if err != nil {
		return false, err
	}

	return want != "" && rev == want, nil
}
