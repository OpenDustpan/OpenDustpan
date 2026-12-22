package postgres_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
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

// TestEnrollmentCodeConformance runs the suite of the enrollment codes.
func TestEnrollmentCodeConformance(t *testing.T) {
	t.Parallel()

	mfatest.RunEnrollment(t, func(t *testing.T) mfatest.EnrollmentStore {
		t.Helper()

		return openUnmanaged(t)
	})
}

// TestTOTPEnrollmentConformance runs the cases that join the TOTP factors with
// the enrollment codes and the session generations.
func TestTOTPEnrollmentConformance(t *testing.T) {
	t.Parallel()

	stepuptest.RunTOTPEnrollment(t, func(t *testing.T) stepuptest.EnrollmentStore {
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
		object := "mfa:complete-" + name
		_, err := s.CompletePending(t.Context(), d, at, c, deniedEntry(object, at))
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s completion: got %v, want mfa.ErrInvalid", name, err)
		}

		if n := countDenied(t, s, object); n != 1 {
			t.Errorf("denied entries of the %s completion = %d, want 1", name, n)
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

// deniedEntry returns a valid denial entry of the scope @server about object.
func deniedEntry(object string, at time.Time) audit.Entry {
	return audit.Entry{
		At:            at,
		Namespace:     audit.ServerScope,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "caller:manage-sign-in",
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "mfa-test",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// countDenied returns the count of denied entries about object.
func countDenied(t *testing.T, s *postgres.Store, object string) int {
	t.Helper()

	var n int

	q := `SELECT COUNT(*) FROM audit_entries WHERE object = $1 AND outcome = 'denied'`
	if err := postgres.Pool(s).QueryRow(t.Context(), q, object).Scan(&n); err != nil {
		t.Fatalf("count the denied entries: %v", err)
	}

	return n
}

// TestMFARefusalsStoreOneDenialEntry sends a refused call of each write port
// of the second factors straight to the store, and counts the denied entries.
// Each refusal stores exactly one denied entry, and Pending.Validate is the
// one refusal that stores none.
func TestMFARefusalsStoreOneDenialEntry(t *testing.T) {
	t.Parallel()

	s := openUnmanaged(t)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	d := mfa.DigestOf([]byte("hostile"))
	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)

	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf([]byte{byte(i)}))
	}

	pending := mfa.Pending{
		CreatedAt:   at,
		ExpiresAt:   at.Add(mfa.PendingLifetime),
		FirstAt:     at,
		ID:          mfa.PendingIDPrefix + "1",
		PersonID:    "prn-missing",
		Method:      mfa.FirstPassword,
		SourceIP:    "192.0.2.1",
		UserAgent:   "mfa-test",
		Failures:    0,
		EnrollsOnly: false,
	}

	refusals := map[string]func(object string) error{
		"create for no person": func(object string) error {
			return s.CreatePending(t.Context(), pending, d, deniedEntry(object, at))
		},
		"complete with a nil completion": func(object string) error {
			_, err := s.CompletePending(t.Context(), d, at, nil, deniedEntry(object, at))

			return err
		},
		"complete with a zero completion": func(object string) error {
			_, err := s.CompletePending(t.Context(), d, at, &mfa.Completion{}, deniedEntry(object, at))

			return err
		},
		"replace for no person": func(object string) error {
			ok, denied := deniedEntry(object+"-ok", at), deniedEntry(object, at)

			return s.ReplaceRecoveryCodes(t.Context(), "prn-missing", ds, ok, denied)
		},
		"use for no person": func(object string) error {
			ok, denied := deniedEntry(object+"-ok", at), deniedEntry(object, at)
			_, err := s.UseRecoveryCode(t.Context(), "prn-missing", d, ok, denied)

			return err
		},
	}

	for name, call := range refusals {
		object := "mfa:hostile-" + strings.ReplaceAll(name, " ", "-")

		if err := call(object); err == nil {
			t.Errorf("%s: no error, want a refusal", name)
		}

		if n := countDenied(t, s, object); n != 1 {
			t.Errorf("%s: denied entries = %d, want 1", name, n)
		}
	}

	invalid := pending
	invalid.Method = "telepathy"

	err := s.CreatePending(t.Context(), invalid, d, deniedEntry("mfa:hostile-validate", at))
	if !errors.Is(err, mfa.ErrInvalid) {
		t.Errorf("create with an invalid value: err = %v, want mfa.ErrInvalid", err)
	}

	if n := countDenied(t, s, "mfa:hostile-validate"); n != 0 {
		t.Errorf("denied entries of Pending.Validate = %d, want 0", n)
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
