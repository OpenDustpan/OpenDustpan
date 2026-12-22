package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	_ audit.EntryReader  = (*Store)(nil)
	_ audit.ObjectLister = (*Store)(nil)
)

// EntryAt implements audit.EntryReader.
func (s *Store) EntryAt(ctx context.Context, ns namespace.Name, seq int64) (audit.Entry, error) {
	row, err := s.queries.GetAuditEntry(ctx, db.GetAuditEntryParams{Namespace: ns.String(), Sequence: seq})
	if errors.Is(err, pgx.ErrNoRows) {
		return audit.Entry{}, fmt.Errorf("%w: %s at %d", audit.ErrEntryNotFound, ns, seq)
	}

	if err != nil {
		return audit.Entry{}, fmt.Errorf("read audit entry: %w", err)
	}

	return fromAuditRow(&row)
}
