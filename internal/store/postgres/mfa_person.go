package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/principal"
)

// requirePerson reads and locks the principal id in the transaction of q and
// returns refusal, wrapped with principal.ErrNotFound, for a principal that
// does not exist or is not a person. Only a person holds a second factor.
//
// Defense in depth: the service that calls the store checks the kind too, and
// the foreign key of the table only needs a row. This check stays so that a
// new caller cannot store a second factor for an agent or a service, and it
// does not rely on the service or on the schema. The row stays locked until
// the end of the transaction.
func requirePerson(ctx context.Context, q *db.Queries, id string, refusal error) error {
	p, err := q.GetLocalUserPrincipal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %w: the principal does not exist", refusal, principal.ErrNotFound)
	}

	if err != nil {
		return fmt.Errorf("select principal: %w", err)
	}

	if p.Kind != string(principal.KindPerson) {
		return fmt.Errorf("%w: %w: the principal is a %s, not a person", refusal, principal.ErrNotFound, p.Kind)
	}

	return nil
}
