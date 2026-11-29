package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// totpQueryEntry returns a valid audit entry in the scope @server.
func totpQueryEntry(action, object string) audit.Entry {
	return audit.Entry{
		At: time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC), Namespace: audit.ServerScope,
		Subject: "admin", IDPSubject: "", TokenID: "", Action: action, Object: object, Version: "",
		ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// TestAcceptStepChecksTheRefusalEntryBeforeAnyWrite sends a refusal entry with
// no action to a call that would succeed: a live reservation and a higher step.
// Only the refusal path appends the entry, so the append check cannot refuse
// it here. The check at the start of AcceptStep alone must refuse it with
// audit.ErrInvalidEntry before the first write: the reservation stays not
// consumed and the step stays unchanged. The test fails when that check is
// removed, because the call then accepts the step.
func TestAcceptStepChecksTheRefusalEntryBeforeAnyWrite(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	a := seedTOTPReservation(t, s)

	bad := totpQueryEntry("", "totp:tot-1")

	err = s.AcceptStep(t.Context(), a, 5, a.At, bad)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("AcceptStep with a refusal entry with no action: err = %v, want ErrInvalidEntry", err)
	}

	var step int64

	err = s.pool.QueryRow(t.Context(), "SELECT last_step FROM mfa_totp_factors WHERE id = 'tot-1'").Scan(&step)
	if err != nil {
		t.Fatalf("read the step: %v", err)
	}

	if step != 0 {
		t.Fatalf("last_step after the refused call = %d, want 0", step)
	}

	var consumed int64

	err = s.pool.QueryRow(t.Context(),
		"SELECT COUNT(*) FROM mfa_totp_attempts WHERE id = $1 AND consumed_at_ms IS NOT NULL", a.ID).Scan(&consumed)
	if err != nil {
		t.Fatalf("read the reservation: %v", err)
	}

	if consumed != 0 {
		t.Fatalf("consumed reservations after the refused call = %d, want 0", consumed)
	}
}

// TestAcceptStepRefusesAReservationOfAFactorThatIsNotActive stores a
// reservation whose factor is the pending factor tot-2 of the person, and not
// the active factor tot-1. The value that AcceptStep gets agrees with that
// row, so only the check of the active factor in the adapter can refuse it.
// The call must fail with stepup.ErrNotFound, and the reservation must stay
// not consumed. The test fails when that check is removed, because the call
// then consumes the reservation and returns stepup.ErrUsed.
func TestAcceptStepRefusesAReservationOfAFactorThatIsNotActive(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	a := seedTOTPReservation(t, s)
	moveReservationToPendingFactor(t, s, a)

	forged := a
	forged.TOTPID = "tot-2"

	err = s.AcceptStep(t.Context(), forged, 5, a.At, totpQueryEntry("person:totp-step-refusal", "totp:tot-2"))
	if !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("AcceptStep with a reservation of a pending factor: err = %v, want ErrNotFound", err)
	}

	var stored, consumed int64

	err = s.pool.QueryRow(t.Context(),
		"SELECT COUNT(*), COUNT(consumed_at_ms) FROM mfa_totp_attempts WHERE id = $1 AND totp_id = 'tot-2'", a.ID).
		Scan(&stored, &consumed)
	if err != nil {
		t.Fatalf("read the reservation: %v", err)
	}

	if stored != 1 || consumed != 0 {
		t.Fatalf("reservation rows after the refused call = %d, consumed = %d; want 1 and 0", stored, consumed)
	}

	wantRefusalEntries(t, s, 1)
}

// wantRefusalEntries fails the test unless the log holds exactly n entries of
// the refusal action that these tests send.
func wantRefusalEntries(t *testing.T, s *Store, n int) {
	t.Helper()

	var got int

	err := s.pool.QueryRow(t.Context(),
		"SELECT COUNT(*) FROM audit_entries WHERE action = 'person:totp-step-refusal'").Scan(&got)
	if err != nil {
		t.Fatalf("count the refusal entries: %v", err)
	}

	if got != n {
		t.Fatalf("refusal entries after the refused call = %d, want %d", got, n)
	}
}

// TestAcceptStepRefusesAChangedCopyOfAReservation sends a copy of a live
// reservation with one changed field: the count, the time, the expiry or the
// factor ID. For the factor ID, the stored row names the pending factor tot-2
// and the copy names the active factor tot-1, so the check of the active factor
// passes. Each other field of the stored row stays as BeginTOTPAttempt wrote
// it, so only the comparison of the copy with the stored row can refuse it. The
// call must fail with stepup.ErrNotFound, the reservation must stay not
// consumed, and the step must stay unchanged. The test fails when that
// comparison is removed, because the call then accepts the step.
func TestAcceptStepRefusesAChangedCopyOfAReservation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		stored func(t *testing.T, s *Store, a stepup.Attempt)
		change func(a *stepup.Attempt)
	}{
		{name: "a changed count", stored: nil, change: func(a *stepup.Attempt) { a.Count++ }},
		{name: "a changed time", stored: nil, change: func(a *stepup.Attempt) { a.At = a.At.Add(time.Second) }},
		{
			name: "a changed expiry", stored: nil,
			change: func(a *stepup.Attempt) { a.ExpiresAt = a.ExpiresAt.Add(time.Minute) },
		},
		{
			name: "a changed factor ID", stored: moveReservationToPendingFactor,
			change: func(a *stepup.Attempt) { a.TOTPID = "tot-1" },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, err := Open(t.Context(), membershipURL(t))
			if err != nil {
				t.Fatalf("open store: %v", err)
			}

			t.Cleanup(s.Close)

			a := seedTOTPReservation(t, s)

			if tc.stored != nil {
				tc.stored(t, s, a)
			}

			forged := a
			tc.change(&forged)

			err = s.AcceptStep(t.Context(), forged, 5, a.At, totpQueryEntry("person:totp-step-refusal", "totp:tot-1"))
			if !errors.Is(err, stepup.ErrNotFound) {
				t.Fatalf("AcceptStep with %s: err = %v, want ErrNotFound", tc.name, err)
			}

			wantReservationKept(t, s, a.ID)
			wantRefusalEntries(t, s, 1)
		})
	}
}

// wantReservationKept fails the test unless the last step of the factor tot-1
// is 0 and the reservation attemptID is not consumed.
func wantReservationKept(t *testing.T, s *Store, attemptID string) {
	t.Helper()

	var step, consumed int64

	err := s.pool.QueryRow(t.Context(), "SELECT last_step FROM mfa_totp_factors WHERE id = 'tot-1'").Scan(&step)
	if err != nil {
		t.Fatalf("read the step: %v", err)
	}

	err = s.pool.QueryRow(t.Context(),
		"SELECT COUNT(consumed_at_ms) FROM mfa_totp_attempts WHERE id = $1", attemptID).Scan(&consumed)
	if err != nil {
		t.Fatalf("read the reservation: %v", err)
	}

	if step != 0 || consumed != 0 {
		t.Fatalf("after the refused call: last_step = %d, consumed = %d; want 0 and 0", step, consumed)
	}
}

// TestAcceptTOTPStepQueryKeepsTheDisable sends a stale reservation of a
// disabled factor straight to the query of the accept, as if the check of the
// reservation in the adapter had failed. The query alone must keep the
// disable. The reservation of the attempt that set the disable still passes.
func TestAcceptTOTPStepQueryKeepsTheDisable(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	a := seedTOTPReservation(t, s)

	execTOTPQuery(t, s, "UPDATE mfa_totp_factors SET disabled = TRUE WHERE id = 'tot-1'")

	if n := acceptTOTPRows(t, s, a.ID, totpQueryPerson); n != 0 || !totpDisabled(t, s) {
		t.Fatalf("a stale reservation: %d rows, disabled %v; want 0 rows and the disable kept", n, totpDisabled(t, s))
	}

	execTOTPQuery(t, s, "UPDATE mfa_totp_attempts SET count = $1 WHERE id = $2", stepup.TOTPDisableLimit, a.ID)

	if n := acceptTOTPRows(t, s, a.ID, totpQueryPerson); n != 1 || totpDisabled(t, s) {
		t.Fatalf("the reservation at the disable limit: %d rows, disabled %v; want 1 row and no disable",
			n, totpDisabled(t, s))
	}
}

// TestAcceptTOTPStepQueryKeepsItsGuards sends a hostile row of the factor
// straight to the query of the step-up accept, as if the check of the adapter
// had failed. The query alone must refuse a pending factor, a factor of another
// person and a step that is not higher.
func TestAcceptTOTPStepQueryKeepsItsGuards(t *testing.T) {
	t.Parallel()

	const readLast = "SELECT last_step FROM mfa_totp_factors WHERE id = 'tot-1'"

	cases := []totpQueryCase{
		{
			name: "a higher step on an active factor passes", setup: "", person: totpQueryPerson,
			want: 1, read: readLast, wantRead: 5,
		},
		{
			name:   "a pending factor gets no row",
			setup:  "UPDATE mfa_totp_factors SET pending = TRUE WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 0,
		},
		{
			name:   "an equal step gets no row",
			setup:  "UPDATE mfa_totp_factors SET last_step = 5 WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 5,
		},
		{
			name:   "a lower step gets no row and keeps the last step",
			setup:  "UPDATE mfa_totp_factors SET last_step = 9 WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 9,
		},
		{
			name: "the factor of another person gets no row", setup: "", person: totpQueryOtherPerson,
			want: 0, read: readLast, wantRead: 0,
		},
	}

	runTOTPQueryCases(t, cases, func(t *testing.T, s *Store, a stepup.Attempt, person string) int64 {
		t.Helper()

		return acceptTOTPRows(t, s, a.ID, person)
	})
}

// seedTOTPReservation makes the person prn-1 with the active factor tot-1, and
// returns one reservation of an attempt on it.
func seedTOTPReservation(t *testing.T, s *Store) stepup.Attempt {
	t.Helper()

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	p := principal.Principal{
		CreatedAt: now, UpdatedAt: now, DisabledAt: time.Time{}, ID: "prn-1", Subject: "subject-prn-1",
		DisplayName: "Name of prn-1", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	err := s.CreatePrincipal(t.Context(), p, totpQueryEntry("person:create", principal.Ref("prn-1")))
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	f := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	err = s.EnrollTOTP(t.Context(), f, totpQueryEntry("person:enroll-totp", "totp:tot-1"))
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}

	err = s.ConfirmTOTP(t.Context(), "prn-1", "tot-1", now, totpQueryEntry("person:confirm-totp", "totp:tot-1"))
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}

	a, err := s.BeginTOTPAttempt(t.Context(), "prn-1", now,
		totpQueryEntry("person:totp-attempt", "totp:tot-1"), totpQueryEntry("person:totp-lockout", "totp:tot-1"))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	return a
}

// moveReservationToPendingFactor enrolls the pending factor tot-2 of the person
// prn-1 and changes the stored reservation a so that it names tot-2.
func moveReservationToPendingFactor(t *testing.T, s *Store, a stepup.Attempt) {
	t.Helper()

	pending := stepup.TOTP{
		ID: "tot-2", PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true,
		PendingUntil: a.At.Add(time.Hour), LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	err := s.EnrollTOTP(t.Context(), pending, totpQueryEntry("person:enroll-totp", "totp:tot-2"))
	if err != nil {
		t.Fatalf("enroll the pending factor: %v", err)
	}

	execTOTPQuery(t, s, "UPDATE mfa_totp_attempts SET totp_id = 'tot-2' WHERE id = $1", a.ID)
}

// execTOTPQuery runs a raw write, as if the adapter had not checked it.
func execTOTPQuery(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()

	_, err := s.pool.Exec(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// acceptTOTPRows runs the query of the accept for the factor tot-1 with the
// reservation attemptID and the person personID, and returns the count of the
// changed rows.
func acceptTOTPRows(t *testing.T, s *Store, attemptID, personID string) int64 {
	t.Helper()

	var n int64

	err := s.inTx(t.Context(), func(q *db.Queries) error {
		var acceptErr error

		n, acceptErr = q.AcceptTOTPStep(t.Context(), db.AcceptTOTPStepParams{
			Step: 5, ID: "tot-1", PersonID: personID, AttemptID: attemptID, DisableLimit: stepup.TOTPDisableLimit,
		})

		return acceptErr
	})
	if err != nil {
		t.Fatalf("accept: %v", err)
	}

	return n
}

// totpDisabled reports whether the factor tot-1 is disabled.
func totpDisabled(t *testing.T, s *Store) bool {
	t.Helper()

	var v bool

	err := s.pool.QueryRow(t.Context(), "SELECT disabled FROM mfa_totp_factors WHERE id = 'tot-1'").Scan(&v)
	if err != nil {
		t.Fatalf("read the factor: %v", err)
	}

	return v
}
