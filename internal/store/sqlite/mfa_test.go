package sqlite_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestMFAConformance runs the recovery code and pending sign-in suites.
func TestMFAConformance(t *testing.T) {
	t.Parallel()

	mfatest.Run(t, func(t *testing.T) mfatest.Store {
		t.Helper()

		return open(t)
	})
}

// failAppendStore adds the audit fault that the TOTP suite asks for.
type failAppendStore struct {
	*sqlite.Store

	t *testing.T
}

// FailAppendOf makes each later append of an entry about object fail.
func (s failAppendStore) FailAppendOf(object string) {
	s.t.Helper()

	q := `CREATE TRIGGER fail_totp_audit BEFORE INSERT ON audit_entries
WHEN NEW.object = '` + strings.ReplaceAll(object, "'", "''") + `'
BEGIN SELECT RAISE(ABORT, 'forced audit failure'); END`

	if _, err := sqlite.DB(s.Store).ExecContext(s.t.Context(), q); err != nil {
		s.t.Fatalf("create the audit fault: %v", err)
	}
}

// TestTOTPConformance runs the TOTP store suite.
func TestTOTPConformance(t *testing.T) {
	t.Parallel()

	stepuptest.RunTOTP(t, func(t *testing.T) stepuptest.TOTPStore {
		t.Helper()

		return failAppendStore{Store: open(t), t: t}
	})
}

// TestCompletePendingZeroCompletion checks that a zero or a missing
// completion makes no session.
func TestCompletePendingZeroCompletion(t *testing.T) {
	t.Parallel()

	s := open(t)

	var d mfa.Digest

	for name, c := range map[string]*mfa.Completion{"nil": nil, "zero": {}} {
		_, err := s.CompletePending(t.Context(), d, time.Now(), c)
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s completion: got %v, want mfa.ErrInvalid", name, err)
		}
	}
}
