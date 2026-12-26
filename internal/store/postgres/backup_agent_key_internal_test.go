package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
)

// The table of a restored backup can lack the checks of the schema, so these
// tests replace it with a table that has none.
const (
	agentKeyBare = `CREATE TABLE agent_hmac_key AS SELECT ref, ciphertext FROM checked_key`
	agentKeyWrap = `INSERT INTO installation_secret_keys (scope_id, wrapper_id, ciphertext, created_at_ms) ` +
		`VALUES ('agent-hmac-key', 'w', decode(repeat('00', 1), 'hex'), 1)`
	agentKeyRow = `INSERT INTO agent_hmac_key (ref, ciphertext) VALUES ('agent-hmac-key', decode(repeat('00', 61), 'hex'))`
)

// TestCheckStagedAgentKey proves that a restore accepts no key or one sealed
// key, and refuses a row that would stop the next start.
func TestCheckStagedAgentKey(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		stmts []string
		want  error
	}{
		{"no key", nil, nil},
		{"one key", []string{agentKeyWrap, agentKeyRow}, nil},
		{"no installation key", []string{agentKeyRow}, backup.ErrCorrupt},
		{"two rows", []string{agentKeyWrap, agentKeyRow, agentKeyRow}, backup.ErrCorrupt},
		{"another name", []string{agentKeyWrap, agentKeyRow, `UPDATE agent_hmac_key SET ref = 'other'`}, backup.ErrCorrupt},
		{"no value", []string{agentKeyWrap, agentKeyRow, `UPDATE agent_hmac_key SET ciphertext = decode(repeat('00', 0), 'hex')`}, backup.ErrCorrupt},
		{"a short value", []string{agentKeyWrap, agentKeyRow, `UPDATE agent_hmac_key SET ciphertext = decode(repeat('00', 60), 'hex')`}, backup.ErrCorrupt},
		{"a long value", []string{agentKeyWrap, agentKeyRow, `UPDATE agent_hmac_key SET ciphertext = decode(repeat('00', 62), 'hex')`}, backup.ErrCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			setup := []string{`ALTER TABLE agent_hmac_key RENAME TO checked_key`, agentKeyBare}
			for _, stmt := range append(setup, tc.stmts...) {
				if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
					t.Fatalf("prepare the row: %v", err)
				}
			}

			err := checkStagedTrustAndAgentRecords(
				t.Context(), s.pool, currentSchema(t, s), time.UnixMilli(1_800_000_000_000),
			)
			if !errors.Is(err, tc.want) {
				t.Fatalf("check = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestAgentKeyColumnChecks proves that the table refuses each bad row alone, for
// a write that skips the store.
func TestAgentKeyColumnChecks(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	for _, stmt := range []string{
		`INSERT INTO agent_hmac_key (ref, ciphertext) VALUES ('other', decode(repeat('00', 61), 'hex'))`,
		`INSERT INTO agent_hmac_key (ref, ciphertext) VALUES ('agent-hmac-key', decode(repeat('00', 0), 'hex'))`,
	} {
		if _, err := s.pool.Exec(t.Context(), stmt); err == nil {
			t.Errorf("the table accepted %q", stmt)
		}
	}

	if _, err := s.pool.Exec(t.Context(), agentKeyRow); err != nil {
		t.Fatalf("write one key: %v", err)
	}
	if _, err := s.pool.Exec(t.Context(), agentKeyRow); err == nil {
		t.Error("the table accepted a second key")
	}
}
