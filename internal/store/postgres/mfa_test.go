package postgres_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/backup/backuptest"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestMFAConformance runs the recovery code and pending sign-in suites.
func TestMFAConformance(t *testing.T) {
	t.Parallel()

	mfatest.Run(t, func(t *testing.T) mfatest.Store {
		t.Helper()

		return openUnmanaged(t)
	})
}

// failAppendStore adds the audit fault that the TOTP suite asks for.
type failAppendStore struct {
	*postgres.Store

	t *testing.T
}

// FailAppendOf makes each later append of an entry about object fail.
func (s failAppendStore) FailAppendOf(object string) {
	s.t.Helper()

	fn := `CREATE FUNCTION fail_totp_audit() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'forced audit failure'; END $$`
	trg := `CREATE TRIGGER fail_totp_audit BEFORE INSERT ON audit_entries
FOR EACH ROW WHEN (NEW.object = '` + strings.ReplaceAll(object, "'", "''") + `')
EXECUTE FUNCTION fail_totp_audit()`

	for _, q := range []string{fn, trg} {
		if _, err := postgres.Pool(s.Store).Exec(s.t.Context(), q); err != nil {
			s.t.Fatalf("create the audit fault: %v", err)
		}
	}
}

// TestTOTPConformance runs the TOTP store suite.
func TestTOTPConformance(t *testing.T) {
	t.Parallel()

	stepuptest.RunTOTP(t, func(t *testing.T) stepuptest.TOTPStore {
		t.Helper()

		return failAppendStore{Store: openUnmanaged(t), t: t}
	})
}

// TestCompletePendingZeroCompletion checks that a zero or a missing
// completion makes no session.
func TestCompletePendingZeroCompletion(t *testing.T) {
	t.Parallel()

	s := openUnmanaged(t)

	var d mfa.Digest

	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	for name, c := range map[string]*mfa.Completion{"nil": nil, "zero": {}} {
		_, err := s.CompletePending(t.Context(), d, at, c)
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s completion: got %v, want mfa.ErrInvalid", name, err)
		}
	}

	var n int

	countErr := postgres.Pool(s).QueryRow(
		t.Context(),
		`SELECT COUNT(*) FROM sessions`,
	).Scan(&n)
	if countErr != nil {
		t.Fatalf("count the session rows: %v", countErr)
	}

	if n != 0 {
		t.Fatalf("session rows after a zero completion = %d, want 0", n)
	}
}

// mfaRestoreStore adds the hooks of the second-factor restore suite to a
// backup store.
type mfaRestoreStore struct {
	*backupStore
}

// FailAppendOf makes each later append of an entry about object fail.
func (s mfaRestoreStore) FailAppendOf(object string) {
	failAppendStore{Store: s.Store, t: s.t}.FailAppendOf(object)
}

// TOTPAttemptRows returns the count of the attempts rows of personID.
func (s mfaRestoreStore) TOTPAttemptRows(personID string) int {
	s.t.Helper()

	var n int

	q := `SELECT COUNT(*) FROM mfa_totp_attempts WHERE person_id = $1`
	if err := postgres.Pool(s.Store).QueryRow(s.t.Context(), q, personID).Scan(&n); err != nil {
		s.t.Fatalf("count the attempts rows: %v", err)
	}

	return n
}

// TestMFARestoreConformance runs the hostile tests of the backup and restore
// rules of the second factors.
func TestMFARestoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	backuptest.RunMFARestore(t, func(t *testing.T) backuptest.MFARestoreStore {
		t.Helper()

		return mfaRestoreStore{backupStore: openBackup(t, base)}
	})
}
