package postgres

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// totpQueryCase is one hostile row for a TOTP query. The setup statement puts
// the stored row in the state under test, the query runs straight on it, and
// the test reads the stored value that the query must keep or change.
type totpQueryCase struct {
	name string
	// setup is a raw write to the seeded factor or reservation. It is empty for
	// the good row.
	setup string
	// person is the person ID that the query gets. The seeded factor belongs to
	// totpQueryPerson.
	person string
	// want is the count of changed rows (or the count that the query answers, 0
	// for no row).
	want int64
	// read is a query of one integer, and wantRead its value after the query.
	read     string
	wantRead int64
}

// totpQueryNow is the time of the seeded rows (2026-11-25T09:00:00Z), in Unix
// milliseconds.
const totpQueryNow int64 = 1795597200000

// totpQueryLockEnd is a lock end that holds at totpQueryNow: one hour later.
const totpQueryLockEnd int64 = totpQueryNow + 3600000

// totpQueryPerson is the person of the seeded factor, and totpQueryOtherPerson
// a person that does not hold it.
const (
	totpQueryPerson      = "prn-1"
	totpQueryOtherPerson = "prn-2"
)

// setFactorColumn returns a raw write that sets the assignment of the seeded
// factor. The assignment is a column name, or a list that ends with one column,
// and the value goes to that last column.
func setFactorColumn(assignment string, value int64) string {
	return fmt.Sprintf("UPDATE mfa_totp_factors SET %s = %d WHERE id = 'tot-1'", assignment, value)
}

// openTOTPQueryStore opens a store on its own migrated database and seeds the
// person prn-1 with the active factor tot-1 and one reservation.
func openTOTPQueryStore(t *testing.T) (*Store, stepup.Attempt) {
	t.Helper()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	return s, seedTOTPReservation(t, s)
}

// runTOTPQueryCases seeds a person, a factor and a reservation for each row,
// applies the setup of the row and runs the query with no check of the adapter
// before it. The query gets the seeded reservation and the person of the row.
func runTOTPQueryCases(
	t *testing.T, cases []totpQueryCase, run func(t *testing.T, s *Store, a stepup.Attempt, person string) int64,
) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, a := openTOTPQueryStore(t)

			if tc.setup != "" {
				execTOTPQuery(t, s, tc.setup)
			}

			got := run(t, s, a, tc.person)
			if got != tc.want {
				t.Fatalf("the query changed %d rows, want %d", got, tc.want)
			}

			var v int64

			err := s.pool.QueryRow(t.Context(), tc.read).Scan(&v)
			if err != nil {
				t.Fatalf("%s: %v", tc.read, err)
			}

			if v != tc.wantRead {
				t.Fatalf("%s = %d, want %d", tc.read, v, tc.wantRead)
			}
		})
	}
}

// TestAcceptTOTPSignInStepQueryKeepsItsGuards sends a hostile row of the
// factor straight to the query of the sign-in step, as if the check of the
// adapter had failed. The query alone must refuse a pending factor, a disabled
// factor, a factor of another person, a held sign-in lock and a step that is
// not higher.
func TestAcceptTOTPSignInStepQueryKeepsItsGuards(t *testing.T) {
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
			name:   "a disabled factor gets no row",
			setup:  "UPDATE mfa_totp_factors SET disabled = TRUE WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 0,
		},
		{
			name: "the factor of another person gets no row", setup: "", person: totpQueryOtherPerson,
			want: 0, read: readLast, wantRead: 0,
		},
		{
			name:   "a held sign-in lock gets no row",
			setup:  setFactorColumn("sign_in_locked_until_ms", totpQueryLockEnd),
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 0,
		},
		{
			name:   "a sign-in lock that ends at the time passes",
			setup:  setFactorColumn("sign_in_locked_until_ms", totpQueryNow),
			person: totpQueryPerson, want: 1, read: readLast, wantRead: 5,
		},
		{
			name:   "an equal step gets no row",
			setup:  "UPDATE mfa_totp_factors SET last_step = 5 WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 5,
		},
		{
			name:   "a lower step gets no row and keeps the last step",
			setup:  "UPDATE mfa_totp_factors SET last_step = 9, sign_in_failures = 3 WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readLast, wantRead: 9,
		},
		{
			name:   "a pass sets the sign-in count to 0",
			setup:  "UPDATE mfa_totp_factors SET sign_in_failures = 3 WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 1,
			read: "SELECT sign_in_failures FROM mfa_totp_factors WHERE id = 'tot-1'", wantRead: 0,
		},
	}

	runTOTPQueryCases(t, cases, func(t *testing.T, s *Store, _ stepup.Attempt, person string) int64 {
		t.Helper()

		var n int64

		err := s.inTx(t.Context(), func(q *db.Queries) error {
			var qErr error

			n, qErr = q.AcceptTOTPSignInStep(t.Context(), db.AcceptTOTPSignInStepParams{
				Step: 5, ID: "tot-1", PersonID: person, AtMs: totpQueryNow,
			})

			return qErr
		})
		if err != nil {
			t.Fatalf("accept the sign-in step: %v", err)
		}

		return n
	})
}

// TestConsumeTOTPAttemptQueryKeepsItsGuards sends a used and an expired
// reservation straight to the query. The query alone must use a reservation
// one time and refuse it at its end.
func TestConsumeTOTPAttemptQueryKeepsItsGuards(t *testing.T) {
	t.Parallel()

	for _, tc := range []consumeCase{
		{name: "a live reservation is used", setup: "", atEnd: false, want: 1, wantRead: totpQueryNow},
		{
			name: "a used reservation gets no row", setup: "UPDATE mfa_totp_attempts SET consumed_at_ms = 12345",
			atEnd: false, want: 0, wantRead: 12345,
		},
		{name: "a reservation at its end gets no row", setup: "", atEnd: true, want: 0, wantRead: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t)
		})
	}
}

// consumeCase is one row of the consume query test. When atEnd is set, the
// query runs at the end time of the reservation.
type consumeCase struct {
	name     string
	setup    string
	atEnd    bool
	want     int64
	wantRead int64
}

// run seeds a reservation, applies the setup, runs the query and reads the
// stored consume time.
func (tc consumeCase) run(t *testing.T) {
	t.Helper()

	s, a := openTOTPQueryStore(t)

	if tc.setup != "" {
		execTOTPQuery(t, s, tc.setup)
	}

	at := totpQueryNow
	if tc.atEnd {
		at = a.ExpiresAt.UnixMilli()
	}

	if n := consumeTOTPAttempt(t, s, a.ID, at); n != tc.want {
		t.Fatalf("the query changed %d rows, want %d", n, tc.want)
	}

	var v int64

	err := s.pool.QueryRow(t.Context(), "SELECT COALESCE(consumed_at_ms, -1) FROM mfa_totp_attempts").Scan(&v)
	if err != nil {
		t.Fatalf("read the reservation: %v", err)
	}

	if v != tc.wantRead {
		t.Fatalf("consumed_at_ms = %d, want %d", v, tc.wantRead)
	}
}

// consumeTOTPAttempt runs the consume query straight on the stored row and
// returns the count of changed rows.
func consumeTOTPAttempt(t *testing.T, s *Store, id string, at int64) int64 {
	t.Helper()

	var n int64

	err := s.inTx(t.Context(), func(q *db.Queries) error {
		var qErr error

		n, qErr = q.ConsumeTOTPAttempt(t.Context(), db.ConsumeTOTPAttemptParams{AtMs: at, ID: id})

		return qErr
	})
	if err != nil {
		t.Fatalf("consume: %v", err)
	}

	return n
}

// TestCountTOTPFailureQueryKeepsItsGuards sends a pending, a disabled, a
// locked and a full factor, and a factor of another person, straight to the
// query of the step-up failure count. The query alone must count none of them.
func TestCountTOTPFailureQueryKeepsItsGuards(t *testing.T) {
	t.Parallel()

	const readFailures = "SELECT failures FROM mfa_totp_factors WHERE id = 'tot-1'"

	cases := []totpQueryCase{
		// The seeded reservation already counted one failure: each row starts at 0.
		{
			name:   "an active factor counts one failure",
			setup:  "UPDATE mfa_totp_factors SET failures = 0 WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 1, read: readFailures, wantRead: 1,
		},
		{
			name:   "a pending factor counts nothing",
			setup:  "UPDATE mfa_totp_factors SET failures = 0, pending = TRUE WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readFailures, wantRead: 0,
		},
		{
			name:   "a disabled factor counts nothing",
			setup:  "UPDATE mfa_totp_factors SET failures = 0, disabled = TRUE WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readFailures, wantRead: 0,
		},
		{
			name:   "the factor of another person counts nothing",
			setup:  "UPDATE mfa_totp_factors SET failures = 0 WHERE id = 'tot-1'",
			person: totpQueryOtherPerson, want: 0, read: readFailures, wantRead: 0,
		},
		{
			name:   "a held lock counts nothing",
			setup:  setFactorColumn("failures = 0, locked_until_ms", totpQueryLockEnd),
			person: totpQueryPerson, want: 0, read: readFailures, wantRead: 0,
		},
		{
			name:   "a lock that ends at the time counts",
			setup:  setFactorColumn("failures = 0, locked_until_ms", totpQueryNow),
			person: totpQueryPerson, want: 1, read: readFailures, wantRead: 1,
		},
		{
			name:   "a factor at the disable limit counts nothing",
			setup:  setFactorColumn("failures", stepup.TOTPDisableLimit),
			person: totpQueryPerson, want: 0, read: readFailures, wantRead: stepup.TOTPDisableLimit,
		},
	}

	runTOTPQueryCases(t, cases, func(t *testing.T, s *Store, _ stepup.Attempt, person string) int64 {
		t.Helper()

		var n int64

		err := s.inTx(t.Context(), func(q *db.Queries) error {
			var qErr error

			count, qErr := q.CountTOTPFailure(t.Context(), db.CountTOTPFailureParams{
				ID: "tot-1", PersonID: person, AtMs: totpQueryNow, MaxFailures: stepup.TOTPDisableLimit,
			})
			if errors.Is(qErr, pgx.ErrNoRows) {
				return nil
			}

			n = int64(count)

			return qErr
		})
		if err != nil {
			t.Fatalf("count the failure: %v", err)
		}

		return n
	})
}

// TestCountTOTPSignInFailureQueryKeepsItsGuards sends a pending factor, a
// factor of another person, a held sign-in lock and a count at the limit
// straight to the query of the sign-in failure count.
func TestCountTOTPSignInFailureQueryKeepsItsGuards(t *testing.T) {
	t.Parallel()

	const readFailures = "SELECT sign_in_failures FROM mfa_totp_factors WHERE id = 'tot-1'"

	cases := []totpQueryCase{
		{
			name: "an active factor counts one failure", setup: "", person: totpQueryPerson,
			want: 1, read: readFailures, wantRead: 1,
		},
		{
			name:   "a pending factor counts nothing",
			setup:  "UPDATE mfa_totp_factors SET pending = TRUE WHERE id = 'tot-1'",
			person: totpQueryPerson, want: 0, read: readFailures, wantRead: 0,
		},
		{
			name: "the factor of another person counts nothing", setup: "", person: totpQueryOtherPerson,
			want: 0, read: readFailures, wantRead: 0,
		},
		{
			name:   "a held sign-in lock counts nothing",
			setup:  setFactorColumn("sign_in_locked_until_ms", totpQueryLockEnd),
			person: totpQueryPerson, want: 0, read: readFailures, wantRead: 0,
		},
		{
			name:   "a sign-in lock that ends at the time counts",
			setup:  setFactorColumn("sign_in_locked_until_ms", totpQueryNow),
			person: totpQueryPerson, want: 1, read: readFailures, wantRead: 1,
		},
		{
			name:   "a count at the limit starts again at 1",
			setup:  setFactorColumn("sign_in_failures", stepup.TOTPSignInMaxFailures),
			person: totpQueryPerson, want: 1, read: readFailures, wantRead: 1,
		},
		{
			name:   "a step-up lock does not stop the count",
			setup:  setFactorColumn("locked_until_ms", totpQueryLockEnd),
			person: totpQueryPerson, want: 1, read: readFailures, wantRead: 1,
		},
	}

	runTOTPQueryCases(t, cases, func(t *testing.T, s *Store, _ stepup.Attempt, person string) int64 {
		t.Helper()

		var n int64

		err := s.inTx(t.Context(), func(q *db.Queries) error {
			var qErr error

			count, qErr := q.CountTOTPSignInFailure(t.Context(), db.CountTOTPSignInFailureParams{
				ID: "tot-1", PersonID: person, AtMs: totpQueryNow, MaxFailures: stepup.TOTPSignInMaxFailures,
			})
			if errors.Is(qErr, pgx.ErrNoRows) {
				return nil
			}

			n = int64(count)

			return qErr
		})
		if err != nil {
			t.Fatalf("count the sign-in failure: %v", err)
		}

		return n
	})
}
