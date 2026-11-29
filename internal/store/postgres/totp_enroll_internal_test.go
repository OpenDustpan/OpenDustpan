package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// TestInsertTOTPFactorRefusesAnIDInUse sends a factor whose ID is in use
// straight to the insert step of the enroll, as if the check of the ID had
// missed a row that another writer added. The step alone must refuse it with
// stepup.ErrInvalid before its first write: the transaction stays usable for
// the audit entry of the denial, and the pending factor of the person stays.
func TestInsertTOTPFactorRefusesAnIDInUse(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	seedTOTPReservation(t, s)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	pending := stepup.TOTP{
		ID: "tot-2", PersonID: "prn-1", Sealed: []byte("sealed-2"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	enroll := totpQueryEntry("person:enroll-totp", "totp:tot-2")

	if enrollErr := s.EnrollTOTP(t.Context(), pending, enroll); enrollErr != nil {
		t.Fatalf("enroll the pending factor: %v", enrollErr)
	}

	used := pending
	used.ID = "tot-1"
	used.Sealed = []byte("sealed-other")

	var insertErr error

	err = s.inTx(t.Context(), func(q *db.Queries) error {
		insertErr = insertTOTPFactor(t.Context(), q, used)

		// The transaction is still usable after the refusal.
		_, readErr := q.TOTPFactorIDInUse(t.Context(), "tot-2")

		return readErr
	})
	if err != nil {
		t.Fatalf("the transaction after the refused insert: %v", err)
	}

	if !errors.Is(insertErr, stepup.ErrInvalid) || !errors.Is(insertErr, errFactorIDTaken) {
		t.Fatalf("an insert of an ID in use: err = %v, want ErrInvalid from the insert", insertErr)
	}

	var n int

	err = s.pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM mfa_totp_factors WHERE id = 'tot-2' AND pending").Scan(&n)
	if err != nil {
		t.Fatalf("read the pending factor: %v", err)
	}

	if n != 1 {
		t.Fatalf("pending factors tot-2 after the refused insert = %d, want 1", n)
	}
}

// TestEnrollTOTPChecksTheFactorIDBeforeTheInsert sends a factor whose ID is in
// use to the enroll step. The check of the ID must refuse it with
// stepup.ErrInvalid. The refusal of the insert has another cause, so the test
// fails when the check of the ID is removed and only the insert refuses.
func TestEnrollTOTPChecksTheFactorIDBeforeTheInsert(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	seedTOTPReservation(t, s)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	used := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: []byte("sealed-other"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	var enrollErr error

	err = s.inTx(t.Context(), func(q *db.Queries) error {
		enrollErr = enrollTOTP(t.Context(), q, used)

		return nil
	})
	if err != nil {
		t.Fatalf("the transaction of the refused enroll: %v", err)
	}

	if !errors.Is(enrollErr, stepup.ErrInvalid) {
		t.Fatalf("an enroll of an ID in use: err = %v, want ErrInvalid", enrollErr)
	}

	if errors.Is(enrollErr, errFactorIDTaken) {
		t.Fatalf("an enroll of an ID in use: err = %v, want the refusal of the ID check, not of the insert",
			enrollErr)
	}
}
