package postgres_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/store/postgres"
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

	for name, c := range map[string]*mfa.Completion{"nil": nil, "zero": {}} {
		_, err := s.CompletePending(t.Context(), d, time.Now(), c)
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s completion: got %v, want mfa.ErrInvalid", name, err)
		}
	}
}
