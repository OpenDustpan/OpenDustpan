package postgres

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

var _ samlreplay.Store = (*Store)(nil)

// UseAssertion implements samlreplay.Store.
func (s *Store) UseAssertion(
	ctx context.Context, providerID string, d samlreplay.Digest, at, until time.Time,
) error {
	// Defense in depth: samlreplay.Assertions checks the same limits; this check
	// stays so that a caller of the store alone cannot write a hostile value.
	if err := samlreplay.Validate(providerID, d, at, until); err != nil {
		return err
	}

	err := s.useOnce(ctx, func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.DeleteEndedAssertion(ctx, db.DeleteEndedAssertionParams{
			ProviderID: providerID, AssertionDigest: d.String(), UntilMs: codec.Millis(at),
		})
	}, func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.InsertUsedAssertion(ctx, db.InsertUsedAssertionParams{
			ProviderID: providerID, AssertionDigest: d.String(), UntilMs: codec.Millis(until),
		})
	})
	if err != nil {
		return fmt.Errorf("record used assertion: %w", err)
	}

	return nil
}

// PruneAssertions implements samlreplay.Store.
func (s *Store) PruneAssertions(ctx context.Context, at time.Time) (int64, error) {
	n, err := s.pruneOnce(ctx, func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.PruneUsedAssertions(ctx, codec.Millis(at))
	})
	if err != nil {
		return 0, fmt.Errorf("prune used assertions: %w", err)
	}

	return n, nil
}
