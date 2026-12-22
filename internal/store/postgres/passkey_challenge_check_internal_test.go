package postgres

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestPasskeyChallengeChecksRefuseASignIn sends rows of a passkey sign-in
// straight to the table, as a write that skipped the store would. The start of a
// sign-in needs no account, so the table holds no row for it. The control row
// passes, so a refusal is the CHECK.
func TestPasskeyChallengeChecksRefuseASignIn(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)

	insert := func(digest, kind, person string) error {
		_, err := s.pool.Exec(t.Context(), `INSERT INTO passkey_challenges
			(digest, kind, principal_id, pending_id, session_id, created_at_ms, expires_at_ms)
			VALUES ($1, $2, $3, '', 'ses-1', 1000, 2000)`, strings.Repeat(digest, 64), kind, person)
		if err != nil {
			return fmt.Errorf("insert: %w", err)
		}

		return nil
	}

	if err := insert("a", "fresh", "prn-1"); err != nil {
		t.Fatalf("insert the control row: %v", err)
	}

	for _, tc := range []struct{ name, digest, kind, person string }{
		{"kind sign-in", "b", "sign-in", "prn-1"},
		{"no person", "c", "fresh", ""},
	} {
		var pgErr *pgconn.PgError
		if err := insert(tc.digest, tc.kind, tc.person); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("%s: err = %v, want a refusal by the CHECK constraint", tc.name, err)
		}
	}
}
