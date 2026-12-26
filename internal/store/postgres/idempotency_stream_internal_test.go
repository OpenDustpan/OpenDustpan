package postgres

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/idempotency"
)

// reserveStream writes a pending record that waits for its fingerprint.
func reserveStream(t *testing.T, s *Store, r idempotency.Ref) {
	t.Helper()
	at := codec.IdempotencyAttempt{Ref: r, Fingerprint: []byte{}, Token: "token", Now: time.Time{}}
	err := s.inTx(t.Context(), func(q *db.Queries) error {
		_, err := startOrFind(t.Context(), q, at)
		return err
	})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
}

// TestAttachChecksTheScopeAlone sends one wrong field at a time directly to the
// update. The row lock before the update hides these conditions in the port.
func TestAttachChecksTheScopeAlone(t *testing.T) {
	t.Parallel()
	s := openKeepLockStore(t, testPostgresURL(t))
	r := idempotency.Ref{Principal: "alice", Method: "POST", Path: "/api/dustpan/v1/p", Key: "k"}
	reserveStream(t, s, r)
	good := db.AttachIdempotencyFingerprintParams{
		Fingerprint: []byte("fingerprint"), Principal: r.Principal, Method: r.Method, Path: r.Path,
		IdemKey: string(r.Key), Token: "token", NowOverrideMs: 0, TtlMs: idempotency.PendingTTL.Milliseconds(),
	}
	q := db.New(s.pool)
	for name, change := range map[string]func(*db.AttachIdempotencyFingerprintParams){
		"principal": func(p *db.AttachIdempotencyFingerprintParams) { p.Principal = "bob" },
		"method":    func(p *db.AttachIdempotencyFingerprintParams) { p.Method = "PUT" },
		"path":      func(p *db.AttachIdempotencyFingerprintParams) { p.Path = "/other" },
		"key":       func(p *db.AttachIdempotencyFingerprintParams) { p.IdemKey = "other" },
		"token":     func(p *db.AttachIdempotencyFingerprintParams) { p.Token = "other" },
	} {
		wrong := good
		change(&wrong)
		if n, err := q.AttachIdempotencyFingerprint(t.Context(), wrong); err != nil || n != 0 {
			t.Errorf("wrong %s changed %d rows, error %v", name, n, err)
		}
	}
	if n, err := q.AttachIdempotencyFingerprint(t.Context(), good); err != nil || n != 1 {
		t.Errorf("the right scope changed %d rows, error %v, want 1", n, err)
	}
}

// TestReservationLockHoldsTheRow proves that a competing writer waits for the
// lock, so that the update reads the clock after the wait.
func TestReservationLockHoldsTheRow(t *testing.T) {
	t.Parallel()
	s := openKeepLockStore(t, testPostgresURL(t))
	r := idempotency.Ref{Principal: "alice", Method: "POST", Path: "/api/dustpan/v1/p", Key: "k"}
	reserveStream(t, s, r)
	err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error {
		_, err := db.New(tx).LockIdempotencyReservation(t.Context(), db.LockIdempotencyReservationParams{
			Principal: r.Principal, Method: r.Method, Path: r.Path, IdemKey: string(r.Key),
		})
		if err != nil {
			return err
		}
		_, err = s.pool.Exec(t.Context(), "SELECT 1 FROM idempotency_records FOR UPDATE NOWAIT")
		if !isLockTimeout(err) {
			t.Errorf("a competing lock gave %v, want a refusal", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("lock the reservation: %v", err)
	}
}
