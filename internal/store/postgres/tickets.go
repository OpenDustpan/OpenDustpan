package postgres

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/session"
)

var _ session.TicketStore = (*Store)(nil)

// UseTicket implements session.TicketStore.
func (s *Store) UseTicket(
	ctx context.Context, providerID string, d session.TicketDigest, at, until time.Time,
) error {
	// Defense in depth: the CAS method and the session.StoreTickets adapter
	// check the same limits; this check stays so that a caller of the store
	// alone cannot write a hostile value.
	if err := session.ValidateTicketUse(providerID, d, at, until); err != nil {
		return err
	}

	err := s.useOnce(ctx, func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.DeleteEndedTicket(ctx, db.DeleteEndedTicketParams{
			ProviderID: providerID, TicketDigest: d.String(), UntilMs: codec.Millis(at),
		})
	}, func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.InsertTicket(ctx, db.InsertTicketParams{
			ProviderID: providerID, TicketDigest: d.String(), UntilMs: codec.Millis(until),
		})
	})
	if err != nil {
		return fmt.Errorf("record used ticket: %w", err)
	}

	return nil
}

// PruneTickets implements session.TicketStore.
func (s *Store) PruneTickets(ctx context.Context, at time.Time) (int64, error) {
	n, err := s.pruneOnce(ctx, func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.PruneUsedTickets(ctx, codec.Millis(at))
	})
	if err != nil {
		return 0, fmt.Errorf("prune used tickets: %w", err)
	}

	return n, nil
}
