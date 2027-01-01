package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// hostileEntryCases returns the pairs of a success entry and a denial entry
// where at least one is of another scope.
func hostileEntryCases(object string) map[string][2]audit.Entry {
	at := mfaGuardAt()
	good := storetest.ServerChange(at, object)
	bad := storetest.ServerChange(at, object)
	bad.Namespace = "team"

	return map[string][2]audit.Entry{
		"success entry of another scope": {bad, good},
		"denial entry of another scope":  {good, bad},
		"both of another scope":          {bad, bad},
	}
}

// TestPersonAuditedTxChecksTheEntriesBeforeFn sends each hostile pair of
// entries straight to the transaction helper. The function must not run: the
// check of the entries before the first write is a layer of its own, and the
// append of the entry must not be the only place that refuses.
func TestPersonAuditedTxChecksTheEntriesBeforeFn(t *testing.T) {
	t.Parallel()

	for name, pair := range hostileEntryCases("mfa:hostile-person") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openMFAGuardStore(t)
			person := mfaGuardPerson(t, s)

			err := s.inPersonAuditedTx(
				t.Context(), person, stepup.ErrInvalid, &personEntries{success: pair[0], denial: pair[1], before: nil},
				func(*db.Queries) error {
					t.Error("fn ran for a hostile entry")

					return nil
				},
			)
			if !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("err = %v, want audit.ErrInvalidEntry", err)
			}
		})
	}
}

// TestEntriesTxChecksTheEntriesBeforeFn is the same hostile test for the
// helper of the pending sign-in calls.
func TestEntriesTxChecksTheEntriesBeforeFn(t *testing.T) {
	t.Parallel()

	for name, pair := range hostileEntryCases("mfa:hostile-entries") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openMFAGuardStore(t)
			success := pair[0]

			err := s.inEntriesTx(t.Context(), &success, pair[1], func(*db.Queries) error {
				t.Error("fn ran for a hostile entry")

				return nil
			})
			if !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("err = %v, want audit.ErrInvalidEntry", err)
			}
		})
	}
}

// reservedFactorWant begins an attempt on the factor of the person, lets
// change break the link between the reservation and its factor, then expects
// the accept to refuse with ErrNotFound, to leave the reservation unconsumed
// and to accept no step.
func reservedFactorWant(t *testing.T, change func(s *Store, person string)) {
	t.Helper()

	const step = 5

	ctx := t.Context()
	at := mfaGuardAt()
	s := openMFAGuardStore(t)
	person := mfaGuardPerson(t, s)

	mfaGuardFactor(t, s, person, 0)

	a, err := s.BeginTOTPAttempt(
		ctx, person, at, storetest.ServerChange(at, "mfa:attempt"), storetest.ServerChange(at, "mfa:lockout"),
	)
	if err != nil {
		t.Fatalf("begin the attempt: %v", err)
	}

	change(s, person)

	if acceptErr := acceptStepIn(ctx, s.queries, a, step, at); !errors.Is(acceptErr, stepup.ErrNotFound) {
		t.Fatalf("accept: err = %v, want ErrNotFound", acceptErr)
	}

	var consumed bool

	crow := s.pool.QueryRow(ctx, `SELECT consumed_at_ms IS NOT NULL FROM mfa_totp_attempts WHERE id = $1`, a.ID)
	if err := crow.Scan(&consumed); err != nil {
		t.Fatalf("read the reservation: %v", err)
	}

	if consumed {
		t.Fatal("the refused accept consumed the reservation")
	}

	var last int64

	row := s.pool.QueryRow(ctx, `SELECT last_step FROM mfa_totp_factors WHERE id = $1`, "tot-guard")
	if err := row.Scan(&last); err != nil {
		t.Fatalf("read the stored step: %v", err)
	}

	if last != 0 {
		t.Fatalf("stored step after the refused accept = %d, want 0", last)
	}
}

// TestReservedFactorRefusesAPendingFactor: the factor is pending again after
// the reservation, so the reservation is not valid for it.
func TestReservedFactorRefusesAPendingFactor(t *testing.T) {
	t.Parallel()

	reservedFactorWant(t, func(s *Store, _ string) {
		err := s.ExecForTest(
			t.Context(),
			`UPDATE mfa_totp_factors SET pending = TRUE WHERE id = $1`,
			"tot-guard",
		)
		if err != nil {
			t.Fatalf("make the factor pending: %v", err)
		}
	})
}

// TestReservedFactorRefusesAFactorOfAnotherPerson: the factor belongs to
// another person after the reservation. A reservation of person A must not
// accept a step on a factor of person B.
func TestReservedFactorRefusesAFactorOfAnotherPerson(t *testing.T) {
	t.Parallel()

	reservedFactorWant(t, func(s *Store, _ string) {
		at := mfaGuardAt()
		other := principal.Principal{
			CreatedAt: at,
			UpdatedAt: at,
			ID:        "prn-other",
			Subject:   "other",
			Kind:      principal.KindPerson,
			Source:    principal.SourceLocal,

			DisabledAt:  time.Time{},
			DisplayName: "",
			Namespace:   "",
			GroupCount:  0,
			BreakGlass:  false,
		}

		err := s.CreatePrincipal(
			t.Context(),
			other,
			storetest.ServerChange(at, principal.Ref(other.ID)),
		)
		if err != nil {
			t.Fatalf("create the other person: %v", err)
		}

		err = s.ExecForTest(
			t.Context(), `UPDATE mfa_totp_factors SET person_id = $1 WHERE id = $2`, other.ID, "tot-guard",
		)
		if err != nil {
			t.Fatalf("move the factor: %v", err)
		}
	})
}

// TestFailMFAPendingSignInCountsNothingAtTheMaximum checks the SQL cap
// directly, without the Go checks of FailPending.
func TestFailMFAPendingSignInCountsNothingAtTheMaximum(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	at := mfaGuardAt()
	s := openMFAGuardStore(t)
	person := mfaGuardPerson(t, s)

	d := mfa.DigestOf([]byte("pending-cap"))
	p := mfa.Pending{
		CreatedAt: at,
		ExpiresAt: at.Add(mfa.PendingLifetime),
		FirstAt:   at,
		ID:        mfa.PendingIDPrefix + "cap",
		PersonID:  person,
		Method:    mfa.FirstPassword,
		SourceIP:  "192.0.2.1",
		UserAgent: "test",

		Failures:    0,
		EnrollsOnly: false,
	}

	if err := s.CreatePending(ctx, p, d, storetest.ServerChange(at, "mfa:pending-cap")); err != nil {
		t.Fatalf("create the pending sign-in: %v", err)
	}

	err := s.ExecForTest(
		ctx, `UPDATE mfa_pending_sign_ins SET failures = $1 WHERE digest = $2`, mfa.PendingMaxFailures, d.String(),
	)
	if err != nil {
		t.Fatalf("set the failures to the maximum: %v", err)
	}

	_, err = s.queries.FailMFAPendingSignIn(ctx, db.FailMFAPendingSignInParams{
		Digest: d.String(), MaxFailures: mfa.PendingMaxFailures,
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("count at the maximum: err = %v, want no rows", err)
	}

	var failures int64

	row := s.pool.QueryRow(ctx, `SELECT failures FROM mfa_pending_sign_ins WHERE digest = $1`, d.String())
	if err := row.Scan(&failures); err != nil {
		t.Fatalf("read the failures: %v", err)
	}

	if failures != int64(mfa.PendingMaxFailures) {
		t.Fatalf("failures after a count at the maximum = %d, want %d", failures, mfa.PendingMaxFailures)
	}
}
