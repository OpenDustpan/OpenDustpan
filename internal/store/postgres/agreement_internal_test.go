package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreKeepsAgreement proves that a restore keeps the live record of the
// signing keys, the admin tokens and the salt.
func TestRestoreKeepsAgreement(t *testing.T) {
	t.Parallel()

	s, _ := openHousekeepingStore(t)

	storetest.CheckAgreementRestore(t, s, func() { stageExport(t, s) }, func() {
		if err := s.ApplyStaging(t.Context()); err != nil {
			t.Fatalf("apply the staged restore: %v", err)
		}
	})
}

// TestAgreementConstraints sends rows past every check of the store. The
// constraints of the tables refuse them alone.
func TestAgreementConstraints(t *testing.T) {
	t.Parallel()

	s, _ := openHousekeepingStore(t)

	for _, tc := range storetest.AgreementRowCases() {
		if _, err := s.pool.Exec(t.Context(), tc.Insert); (err == nil) != tc.OK {
			t.Errorf("insert %s = %v, want success: %t", tc.Name, err, tc.OK)
		}
	}
}

// agreementGuide is the guide with the statements that repair the record.
const agreementGuide = "../../../docs/guides/several-instances.md"

// TestAgreementRepair damages the record in the database and repairs it with
// the statements of the guide.
func TestAgreementRepair(t *testing.T) {
	t.Parallel()

	guide, err := os.ReadFile(agreementGuide)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	storetest.CheckAgreementGuide(t, string(guide), "public"+controlSuffix+".")

	s, _ := openHousekeepingStore(t)

	var live string
	if err := s.pool.QueryRow(t.Context(), "SELECT current_schema()").Scan(&live); err != nil {
		t.Fatalf("read the schema: %v", err)
	}

	storetest.CheckAgreementRepair(t, s, pgIdent(live+controlSuffix)+".", func(statement string) {
		if _, err := s.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	})
}

// startWhileLocked runs use while another start holds the lock of the scope
// @server, with the row of insert not committed. It waits until pg_locks shows
// the second start as a waiter, commits the first one, and returns the error of
// the second one. So the order of the two starts does not depend on a time.
func startWhileLocked(t *testing.T, use installation.StartUse, insert string, args ...any) error {
	t.Helper()

	s, _ := openHousekeepingStore(t)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer func() {
		if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back the first start: %v", err)
		}
	}()

	if err := s.queries.WithTx(tx).LockServerAuditScope(ctx); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	if _, err := tx.Exec(ctx, insert, args...); err != nil {
		t.Fatalf("write the row of the first start: %v", err)
	}

	entry := storetest.ServerChange(use.At, "agreement")
	done := make(chan error, 1)

	go func() {
		_, err := s.RecordStart(ctx, use, &installation.StartEntries{SigningKey: entry, Tokens: entry})
		done <- err
	}()

	waitForWaitingStart(ctx, t, s, done)

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the first start: %v", err)
	}

	return <-done
}

// waitForWaitingStart polls pg_locks until the second start waits for an
// advisory lock. The test has a database of its own, so no other test counts.
// It fails at once when the start ends without a wait.
func waitForWaitingStart(ctx context.Context, t *testing.T, s *Store, done <-chan error) {
	t.Helper()

	const query = `SELECT EXISTS (
		SELECT 1 FROM pg_locks
		WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
	)`

	for {
		var waiting bool
		if err := s.pool.QueryRow(ctx, query).Scan(&waiting); err != nil {
			t.Fatalf("the second start did not wait for the lock: %v", err)
		}

		if waiting {
			return
		}

		select {
		case err := <-done:
			t.Fatalf("the second start ended before the first one committed: %v", err)
		default:
		}
	}
}

// TestAgreementLockOrdersSigningKeys proves that a start waits for a start that
// did not commit yet, and then sees its signing key.
func TestAgreementLockOrdersSigningKeys(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1).UTC()
	first := installation.SigningKeyUse{
		PublicKey: "11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=", Instance: "i-1", Accepts: nil,
	}
	second := installation.SigningKeyUse{
		PublicKey: "PUAXw+hDiVqStwqnTRt+vJyYLM8uxJaMwM1V8Sr0Zgw=", Instance: "i-2", Accepts: nil,
	}

	row, err := first.Row(at)
	if err != nil {
		t.Fatalf("row: %v", err)
	}

	err = startWhileLocked(t, installation.StartUse{At: at, SigningKey: &second, Tokens: nil},
		"INSERT INTO audit_signing_keys (key_id, public_key, recorded_at_ms, recorded_by) VALUES ($1, $2, 1, 'i-1')",
		row.ID, row.PublicKey)
	if !errors.Is(err, installation.ErrSigningKeyUnknown) {
		t.Errorf("second start = %v, want ErrSigningKeyUnknown", err)
	}
}

// TestAgreementLockOrdersTokens proves the same for the tokens: the second start
// sees the salt of the first one.
func TestAgreementLockOrdersTokens(t *testing.T) {
	t.Parallel()

	hashing := installation.TokenHashing{
		Salt: make([]byte, installation.MinTokenSaltBytes), MemoryKiB: 19456, Iterations: 2, Parallelism: 1,
	}
	tokens := installation.TokenUse{
		Instance: "i-2", Verifiers: []string{hashing.VerifierPrefix() + "va"}, Hashing: hashing,
	}

	err := startWhileLocked(
		t,
		installation.StartUse{At: time.UnixMilli(1).UTC(), SigningKey: nil, Tokens: &tokens},
		"INSERT INTO bootstrap_token_hashing (id, salt, memory_kib, iterations, parallelism) VALUES (1, $1, 19456, 2, 1)",
		[]byte("0123456789abcdef"),
	)
	if !errors.Is(err, installation.ErrTokenHashingStale) {
		t.Errorf("second start = %v, want ErrTokenHashingStale", err)
	}
}
