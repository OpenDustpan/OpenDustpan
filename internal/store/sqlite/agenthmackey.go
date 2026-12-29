package sqlite

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// ReadAgentHMACKey returns the sealed installation row.
func (s *Store) ReadAgentHMACKey(ctx context.Context) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.queries.GetAgentHMACKey(ctx)
	if err != nil {
		return nil, agent.ErrHMACKeyRead
	}
	if len(rows) == 0 {
		return nil, agent.ErrHMACKeyMissing
	}
	// Defense in depth: this check does not rely on the checks of the schema
	// and of the staged restore.
	if len(rows) != 1 || rows[0].Ref != agent.HMACKeyID || len(rows[0].Ciphertext) == 0 {
		return nil, agent.ErrHMACKeyInvalid
	}
	return rows[0].Ciphertext, nil
}

// CreateAgentHMACKey commits the first insert and its audit entry together.
func (s *Store) CreateAgentHMACKey(ctx context.Context, sealed []byte, at time.Time) error {
	// Defense in depth: reject empty input before the database constraint.
	if len(sealed) == 0 || at.IsZero() {
		return agent.ErrHMACKeyInvalid
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	err := s.inTx(ctx, func(q *db.Queries) error {
		n, err := q.InsertAgentHMACKey(ctx, sealed)
		if err != nil || n == 0 {
			return err
		}
		e := agent.HMACKeyEntry(at)
		return appendScopedEntry(ctx, q, &e)
	})
	if err != nil {
		return agent.ErrHMACKeyCreate
	}
	return nil
}
