package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func mfaGuardAt() time.Time {
	return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
}

func openMFAGuardStore(t *testing.T) *Store {
	t.Helper()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
	}

	return openStoreURL(t, pgtest.MigratedURL(t, base))
}

func mfaGuardPerson(t *testing.T, s *Store) string {
	t.Helper()

	const id = "prn-guard"

	at := mfaGuardAt()
	p := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          id,
		Subject:     "guard",
		DisplayName: "",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := s.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(id))); err != nil {
		t.Fatalf("create the person: %v", err)
	}

	return id
}

func mfaGuardFactor(t *testing.T, s *Store, person string, lastStep int64) {
	t.Helper()

	err := s.queries.CreateTOTPFactor(t.Context(), db.CreateTOTPFactorParams{
		ID:             "tot-guard",
		PersonID:       person,
		Sealed:         []byte{1},
		Pending:        false,
		PendingUntilMs: 0,
		LastStep:       lastStep,
		Failures:       0,
		LockedUntilMs:  0,
		Disabled:       false,
	})
	if err != nil {
		t.Fatalf("create the factor: %v", err)
	}
}

// TestAcceptStepRefusesAReplayWithoutTheSQLGuard plants a trigger that lowers
// the stored step when the reservation is consumed. The Go guard must refuse
// the equal step before that trigger can let the SQL accept it.
func TestAcceptStepRefusesAReplayWithoutTheSQLGuard(t *testing.T) {
	t.Parallel()

	const step = 5

	ctx := t.Context()
	at := mfaGuardAt()
	s := openMFAGuardStore(t)
	person := mfaGuardPerson(t, s)

	mfaGuardFactor(t, s, person, 0)

	a, err := s.BeginTOTPAttempt(
		ctx,
		person,
		at,
		storetest.ServerChange(at, "mfa:attempt"),
		storetest.ServerChange(at, "mfa:lockout"),
	)
	if err != nil {
		t.Fatalf("begin the attempt: %v", err)
	}

	execErr := s.ExecForTest(
		ctx,
		`UPDATE mfa_totp_factors SET last_step = $1 WHERE id = $2`,
		step,
		"tot-guard",
	)
	if execErr != nil {
		t.Fatalf("set the stored step: %v", execErr)
	}

	fn := `CREATE FUNCTION lower_last_step() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN UPDATE mfa_totp_factors SET last_step = 0 WHERE id = NEW.totp_id; RETURN NEW; END $$`
	trg := `CREATE TRIGGER lower_last_step AFTER UPDATE ON mfa_totp_attempts
FOR EACH ROW WHEN (OLD.consumed_at_ms IS NULL AND NEW.consumed_at_ms IS NOT NULL)
EXECUTE FUNCTION lower_last_step()`

	for _, q := range []string{fn, trg} {
		if err := s.ExecForTest(ctx, q); err != nil {
			t.Fatalf("create the trigger: %v", err)
		}
	}

	if err := acceptStepIn(ctx, s.queries, a, step, at); !errors.Is(err, stepup.ErrUsed) {
		t.Fatalf("accept of an equal step: err = %v, want ErrUsed", err)
	}
}

// TestAcceptTOTPStepRefusesAnEqualStep checks the SQL guard directly, without
// the Go guard of acceptStepIn.
func TestAcceptTOTPStepRefusesAnEqualStep(t *testing.T) {
	t.Parallel()

	const step = 5

	ctx := t.Context()
	s := openMFAGuardStore(t)
	person := mfaGuardPerson(t, s)

	mfaGuardFactor(t, s, person, step)

	n, err := s.queries.AcceptTOTPStep(ctx, db.AcceptTOTPStepParams{Step: step, ID: "tot-guard"})
	if err != nil {
		t.Fatalf("accept the equal step: %v", err)
	}

	if n != 0 {
		t.Fatalf("rows accepted for an equal step = %d, want 0", n)
	}
}

// TestSignInLockGuardHoldsUntilTheLockEnds checks the defense-in-depth guard
// that the sign-in code applies before the SQL lock condition.
func TestSignInLockGuardHoldsUntilTheLockEnds(t *testing.T) {
	t.Parallel()

	at := mfaGuardAt()
	c := signInCheck{personID: "", totpID: "", at: at}

	if !c.locked(db.MfaTotpFactor{
		ID:                  "",
		PersonID:            "",
		Sealed:              nil,
		Pending:             false,
		PendingUntilMs:      0,
		LastStep:            0,
		Failures:            0,
		LockedUntilMs:       0,
		Disabled:            false,
		SignInFailures:      0,
		SignInLockedUntilMs: codec.Millis(at) + 1,
	}) {
		t.Fatal("the lock does not hold before its end")
	}

	if c.locked(db.MfaTotpFactor{
		ID:                  "",
		PersonID:            "",
		Sealed:              nil,
		Pending:             false,
		PendingUntilMs:      0,
		LastStep:            0,
		Failures:            0,
		LockedUntilMs:       0,
		Disabled:            false,
		SignInFailures:      0,
		SignInLockedUntilMs: codec.Millis(at),
	}) {
		t.Fatal("the lock holds at its end")
	}
}

// TestCheckRecoveryDigestsRefusesARepeatedDigest checks the Go guard that the
// SQL unique constraint also enforces.
func TestCheckRecoveryDigestsRefusesARepeatedDigest(t *testing.T) {
	t.Parallel()

	ds := make([]mfa.Digest, mfa.RecoveryCodeCount)
	for i := range ds {
		ds[i] = mfa.DigestOf([]byte("repeated"))
	}

	if err := checkRecoveryDigests(ds); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("repeated digests: err = %v, want ErrInvalid", err)
	}
}
