package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/runner"
)

// TestNonceEndsAfterItsExpiry deletes the nonces that ended at one time. At its
// expiry a nonce is still there, so a replay is refused. One millisecond later it
// is gone.
func TestNonceEndsAfterItsExpiry(t *testing.T) {
	t.Parallel()

	const expiry = 1_000

	s := openAt(t, membershipURL(t), "")

	err := s.inTx(t.Context(), func(q *db.Queries) error {
		arg := db.UseRunnerNonceParams{Subject: "rn-1", Nonce: "0123456789abcdef0123456789abcdef", ExpiresAtMs: expiry}

		for _, step := range []struct {
			deleteAt int64
			want     bool
		}{{0, true}, {expiry, false}, {expiry + 1, true}} {
			if err := q.DeleteExpiredRunnerNonces(t.Context(), step.deleteAt); err != nil {
				return err
			}

			kept, err := keepNonce(t.Context(), q, arg)
			if err != nil {
				return err
			}

			if kept != step.want {
				t.Errorf("a use after the delete at %d kept the nonce = %v, want %v", step.deleteAt, kept, step.want)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("use the nonce: %v", err)
	}
}

// TestUseNonceDeletesEndedNonces stores a nonce that ended and one that did not.
// The use of another nonce must delete only the first, or the table grows for
// ever.
func TestUseNonceDeletesEndedNonces(t *testing.T) {
	t.Parallel()

	const ended, live = "00000000000000000000000000000001", "00000000000000000000000000000002"

	s := openAt(t, membershipURL(t), "")

	now, err := s.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("read the clock of the store: %v", err)
	}

	keep := func(nonce string, expires time.Time) bool {
		var kept bool

		txErr := s.inTx(t.Context(), func(q *db.Queries) error {
			arg := db.UseRunnerNonceParams{Subject: "rn-1", Nonce: nonce, ExpiresAtMs: expires.UnixMilli()}

			ok, keepErr := keepNonce(t.Context(), q, arg)
			kept = ok

			return keepErr
		})
		if txErr != nil {
			t.Fatalf("keep a nonce: %v", txErr)
		}

		return kept
	}

	keep(ended, now.Add(-time.Millisecond))
	keep(live, now.Add(runner.NonceTTL))

	if err = s.Runners().UseNonce(t.Context(), "rn-2", ended, now.Add(runner.NonceTTL)); err != nil {
		t.Fatalf("use another nonce: %v", err)
	}

	if !keep(ended, now.Add(runner.NonceTTL)) || keep(live, now.Add(runner.NonceTTL)) {
		t.Error("the use of another nonce kept a nonce that ended, or deleted a live one")
	}
}

// keepNonce uses the nonce of arg and reports whether the store kept it.
func keepNonce(ctx context.Context, q *db.Queries, arg db.UseRunnerNonceParams) (bool, error) {
	_, err := q.UseRunnerNonce(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}

	return err == nil, err
}
