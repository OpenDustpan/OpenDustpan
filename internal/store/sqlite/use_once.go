package sqlite

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/session"
)

var (
	_ session.TicketStore = (*Store)(nil)
	_ samlreplay.Store    = (*Store)(nil)
)

// onceRecord is one use of a value that works once: the provider that gave the
// value, the digest of the value, the time of the use and the end of the record.
type onceRecord struct {
	at, until        time.Time
	provider, digest string
}

// onceParams is the shape of the parameters of each statement on one record.
type onceParams interface {
	~struct {
		ProviderID string
		Digest     string
		UntilMs    int64
	}
}

// onceWrite is one statement on the record of a provider and a digest. It
// returns how many rows it changed.
type onceWrite func(ctx context.Context, q *db.Queries, provider, digest string, at time.Time) (int64, error)

// onceStatement returns the generated statement run as a onceWrite.
func onceStatement[P onceParams](run func(*db.Queries, context.Context, P) (int64, error)) onceWrite {
	return func(ctx context.Context, q *db.Queries, provider, digest string, at time.Time) (int64, error) {
		return run(q, ctx, P{ProviderID: provider, Digest: digest, UntilMs: codec.Millis(at)})
	}
}

// onceTable holds the statements of one table of one-use records. The insert
// does nothing when a live record exists.
type onceTable struct {
	deleteEnded onceWrite
	insert      onceWrite
	prune       func(q *db.Queries, ctx context.Context, untilMs int64) (int64, error)
	name        string
}

// usedTickets returns the statements of the used CAS tickets.
func usedTickets() onceTable {
	return onceTable{
		name:        "ticket",
		deleteEnded: onceStatement((*db.Queries).DeleteEndedTicket),
		insert:      onceStatement((*db.Queries).InsertTicket),
		prune:       (*db.Queries).PruneUsedTickets,
	}
}

// usedAssertions returns the statements of the used SAML assertions.
func usedAssertions() onceTable {
	return onceTable{
		name:        "assertion",
		deleteEnded: onceStatement((*db.Queries).DeleteEndedAssertion),
		insert:      onceStatement((*db.Queries).InsertUsedAssertion),
		prune:       (*db.Queries).PruneUsedAssertions,
	}
}

// useOnce records r in one transaction: it deletes the ended record of the same
// key, if any, and inserts the new one. Exactly one of any number of concurrent
// calls inserts, and each other call gets session.ErrReplay.
func (s *Store) useOnce(ctx context.Context, t onceTable, r onceRecord) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := t.deleteEnded(ctx, q, r.provider, r.digest, r.at); err != nil {
			return fmt.Errorf("delete ended record: %w", err)
		}

		n, err := t.insert(ctx, q, r.provider, r.digest, r.until)
		if err != nil {
			return fmt.Errorf("insert record: %w", err)
		}

		if n != 1 {
			return session.ErrReplay
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("record used %s: %w", t.name, err)
	}

	return nil
}

// pruneOnce deletes the records of t that ended at or before at, and returns how
// many it deleted.
func (s *Store) pruneOnce(ctx context.Context, t onceTable, at time.Time) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var n int64

	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error

		n, err = t.prune(q, ctx, codec.Millis(at))

		return err
	})
	if err != nil {
		return 0, fmt.Errorf("prune used %ss: %w", t.name, err)
	}

	return n, nil
}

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

	return s.useOnce(ctx, usedTickets(), onceRecord{at: at, until: until, provider: providerID, digest: d.String()})
}

// UseAssertion implements samlreplay.Store.
func (s *Store) UseAssertion(
	ctx context.Context, providerID string, d samlreplay.Digest, at, until time.Time,
) error {
	// Defense in depth: samlreplay.Assertions checks the same limits; this check
	// stays so that a caller of the store alone cannot write a hostile value.
	if err := samlreplay.Validate(providerID, d, at, until); err != nil {
		return err
	}

	return s.useOnce(ctx, usedAssertions(), onceRecord{at: at, until: until, provider: providerID, digest: d.String()})
}

// PruneTickets implements session.TicketStore.
func (s *Store) PruneTickets(ctx context.Context, at time.Time) (int64, error) {
	return s.pruneOnce(ctx, usedTickets(), at)
}

// PruneAssertions implements samlreplay.Store.
func (s *Store) PruneAssertions(ctx context.Context, at time.Time) (int64, error) {
	return s.pruneOnce(ctx, usedAssertions(), at.Add(-samlreplay.PruneDelay))
}
