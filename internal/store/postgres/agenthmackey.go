package postgres

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
)

// ReadAgentHMACKey returns the sealed installation row.
func (s *Store) ReadAgentHMACKey(ctx context.Context) ([]byte, error) {
	rows, err := s.queries.GetAgentHMACKey(ctx)
	if err != nil {
		return nil, agent.ErrHMACKey
	}
	if len(rows) == 0 {
		return nil, agent.ErrHMACKeyMissing
	}
	// Defense in depth: check restored rows independently of the schema.
	if len(rows) != 1 || rows[0].Ref != agent.HMACKeyID || len(rows[0].Ciphertext) == 0 {
		return nil, agent.ErrHMACKey
	}
	return rows[0].Ciphertext, nil
}

// CreateAgentHMACKey commits the first insert and its audit entry together.
func (s *Store) CreateAgentHMACKey(ctx context.Context, sealed []byte, at time.Time) error {
	// Defense in depth: reject empty input before the database constraint.
	if len(sealed) == 0 || at.IsZero() {
		return agent.ErrHMACKey
	}
	err := s.inServerAuditTx(ctx, func(tx serverAuditTx) error {
		n, err := tx.q.InsertAgentHMACKey(ctx, sealed)
		if err != nil || n == 0 {
			return err
		}
		e := agent.HMACKeyEntry(at)
		return appendScopedServerEntry(ctx, tx, &e)
	})
	if err != nil {
		return agent.ErrHMACKey
	}
	return nil
}
