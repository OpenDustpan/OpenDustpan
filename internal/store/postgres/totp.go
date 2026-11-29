package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
)

var _ stepup.TOTPStore = (*Store)(nil)

// errSignInCountLost is the error of a failed sign-in check whose count changed
// no row for the active factor that is not locked. It is an internal fault.
var errSignInCountLost = errors.New("the sign-in count changed no row")

// errFactorIDTaken is the cause of an enroll that the insert refused: a row
// with the factor ID came after the check of the ID. It wraps under
// stepup.ErrInvalid, so that a test can tell the two refusals apart.
var errFactorIDTaken = errors.New("another writer took the factor ID")

// Limits of a TOTP factor row. The schema holds the same limits in CHECK
// clauses.
const (
	totpIDPrefix       = "tot-"
	attemptIDPrefix    = "tra-"
	maxTOTPIDLength    = 128
	maxSealedTOTPBytes = 4096
)

// EnrollTOTP implements stepup.TOTPStore.
func (s *Store) EnrollTOTP(ctx context.Context, f stepup.TOTP, e audit.Entry) error {
	if err := checkNewTOTP(f); err != nil {
		return s.recordRefusal(ctx, e, err)
	}

	var refused error

	err := s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		err := enrollTOTP(ctx, q, f)

		// A refusal wrote nothing. The transaction commits, so that e is the
		// audit record of the denial.
		if errors.Is(err, stepup.ErrInvalid) {
			refused = err

			return nil
		}

		return err
	})
	if err != nil {
		return err
	}

	return refused
}

// enrollTOTP replaces the pending factor of the person with f in the
// transaction of q. It returns stepup.ErrInvalid before its first write, so
// that the caller commits the audit entry of the denial.
//
// A row with the ID that another writer adds after the check makes the
// insert add no row. The insert comes before the delete of the pending factor,
// so that refusal also returns stepup.ErrInvalid before the first write, and
// the transaction stays usable for the entry.
func enrollTOTP(ctx context.Context, q *db.Queries, f stepup.TOTP) error {
	n, err := q.PrincipalExists(ctx, f.PersonID)
	if err != nil {
		return fmt.Errorf("select person: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: the person of the factor does not exist", stepup.ErrInvalid)
	}

	// Defense in depth: the insert uses ON CONFLICT (id) DO NOTHING and
	// refuses a used ID too; this check stays so that the refusal is
	// stepup.ErrInvalid before the first write, and it does not rely on that
	// insert.
	used, err := q.TOTPFactorIDInUse(ctx, f.ID)
	if err != nil {
		return fmt.Errorf("select the factor ID: %w", err)
	}

	if used != 0 {
		return fmt.Errorf("%w: the factor ID is in use", stepup.ErrInvalid)
	}

	return insertTOTPFactor(ctx, q, f)
}

// insertTOTPFactor inserts the pending factor f and then deletes the other
// pending factors of the person, in the transaction of q. For a factor ID in
// use it returns stepup.ErrInvalid before its first write, and the statement
// that found the ID does not fail, so the transaction stays usable.
//
// Defense in depth: enrollTOTP checks the ID before this step, and the lock of
// the scope @server serializes the enrolls. This check stays so that a row
// that another writer adds after the check cannot make the insert fail, and it
// does not rely on the lock.
func insertTOTPFactor(ctx context.Context, q *db.Queries, f stepup.TOTP) error {
	inserted, err := q.EnrollTOTPFactor(ctx, db.EnrollTOTPFactorParams{
		ID:             f.ID,
		PersonID:       f.PersonID,
		Sealed:         f.Sealed,
		PendingUntilMs: codec.Millis(f.PendingUntil),
	})
	if err != nil {
		return fmt.Errorf("insert the factor: %w", err)
	}

	if inserted == 0 {
		return fmt.Errorf("%w: %w", stepup.ErrInvalid, errFactorIDTaken)
	}

	others := db.DeletePendingTOTPFactorsOfPersonParams{PersonID: f.PersonID, KeepID: f.ID}

	if _, err = q.DeletePendingTOTPFactorsOfPerson(ctx, others); err != nil {
		return fmt.Errorf("delete the pending factor: %w", err)
	}

	return nil
}

// recordRefusal commits e, the audit entry of the denial, in its own
// transaction and returns refusal: the check that refused came before any
// transaction, so nothing else is written. When the entry cannot be written, it
// returns both errors.
func (s *Store) recordRefusal(ctx context.Context, e audit.Entry, refusal error) error {
	if err := s.inAuditedTx(ctx, e, func(*db.Queries) error { return nil }); err != nil {
		return errors.Join(refusal, err)
	}

	return refusal
}

// checkNewTOTP returns stepup.ErrInvalid for a factor that is not a new
// pending factor.
//
// Defense in depth: the CHECK clauses of mfa_totp_factors refuse the same
// values, and the service builds the factor. This check stays so that a new
// caller cannot send a factor that the service never builds, and it does not
// rely on the schema.
func checkNewTOTP(f stepup.TOTP) error {
	switch {
	case !strings.HasPrefix(f.ID, totpIDPrefix) || !ident.Valid(f.ID, maxTOTPIDLength):
		return fmt.Errorf("%w: factor ID", stepup.ErrInvalid)
	case !ident.Valid(f.PersonID, maxTOTPIDLength):
		return fmt.Errorf("%w: person ID", stepup.ErrInvalid)
	case len(f.Sealed) == 0 || len(f.Sealed) > maxSealedTOTPBytes:
		return fmt.Errorf("%w: sealed secret of %d bytes, want 1 to %d", stepup.ErrInvalid, len(f.Sealed),
			maxSealedTOTPBytes)
	default:
		return checkNewTOTPState(f)
	}
}

// checkNewTOTPState returns stepup.ErrInvalid for a factor that is not
// pending, or that has a step, a failure, a lock or a disable already.
func checkNewTOTPState(f stepup.TOTP) error {
	switch {
	case !f.Pending || f.PendingUntil.IsZero():
		return fmt.Errorf("%w: a new factor is pending and has the end of its wait", stepup.ErrInvalid)
	case f.LastStep != 0 || f.Failures != 0 || !f.LockedUntil.IsZero() || f.Disabled ||
		f.SignInFailures != 0 || !f.SignInLockedUntil.IsZero():
		return fmt.Errorf("%w: a new factor has no step, no failure, no lock and no disable", stepup.ErrInvalid)
	default:
		return nil
	}
}

// checkTOTPRef returns stepup.ErrInvalid for a person ID or a factor ID that
// is not an identifier, or a factor ID with no factor prefix.
//
// Defense in depth: the service validates it too; this check stays so that a
// new caller cannot skip it.
func checkTOTPRef(personID, id string) error {
	switch {
	case !strings.HasPrefix(id, totpIDPrefix) || !ident.Valid(id, maxTOTPIDLength):
		return fmt.Errorf("%w: factor ID", stepup.ErrInvalid)
	case !ident.Valid(personID, maxTOTPIDLength):
		return fmt.Errorf("%w: person ID", stepup.ErrInvalid)
	default:
		return nil
	}
}

// ConfirmTOTP implements stepup.TOTPStore. It deletes the earlier factors of
// the person, and the foreign key of the reservations ends theirs. It revokes
// no credential, because the store keeps no step-up credential.
func (s *Store) ConfirmTOTP(ctx context.Context, personID, id string, at time.Time, e audit.Entry) error {
	if err := checkTOTPRef(personID, id); err != nil {
		return s.recordRefusal(ctx, e, err)
	}

	var refused error

	err := s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		n, err := q.ConfirmTOTPFactor(ctx, db.ConfirmTOTPFactorParams{
			ID:       id,
			PersonID: personID,
			AtMs:     codec.Millis(at),
		})
		if err != nil {
			return fmt.Errorf("confirm the factor: %w", err)
		}

		if n == 0 {
			// The refusal wrote nothing. The transaction commits, so that e is
			// the audit record of the denial.
			refused = missingPendingTOTP(ctx, q, personID, id)
			if errors.Is(refused, stepup.ErrNotFound) || errors.Is(refused, stepup.ErrExpired) {
				return nil
			}

			return refused
		}

		others := db.DeleteOtherTOTPFactorsOfPersonParams{PersonID: personID, ID: id}

		if _, err := q.DeleteOtherTOTPFactorsOfPerson(ctx, others); err != nil {
			return fmt.Errorf("delete the earlier factors: %w", err)
		}

		return nil
	})
	if err != nil {
		return err
	}

	return refused
}

// missingPendingTOTP returns the error of a confirm that changed no row: the
// wait of a pending factor ended, or there is no such pending factor.
func missingPendingTOTP(ctx context.Context, q *db.Queries, personID, id string) error {
	_, err := q.PendingTOTPFactorByID(ctx, db.PendingTOTPFactorByIDParams{ID: id, PersonID: personID})
	if errors.Is(err, pgx.ErrNoRows) {
		return stepup.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select the pending factor: %w", err)
	}

	return stepup.ErrExpired
}

// TOTP implements stepup.TOTPStore.
func (s *Store) TOTP(ctx context.Context, personID string) (stepup.TOTP, error) {
	// Defense in depth: the service validates the person ID too; this check stays so that a new caller cannot skip it.
	if !ident.Valid(personID, maxTOTPIDLength) {
		return stepup.TOTP{}, fmt.Errorf("%w: person ID", stepup.ErrInvalid)
	}

	return activeTOTP(ctx, s.queries, personID)
}

// activeTOTP reads the active factor of the person, or returns
// stepup.ErrNotFound.
func activeTOTP(ctx context.Context, q *db.Queries, personID string) (stepup.TOTP, error) {
	return factorFromRead(q.TOTPFactorOfPerson(ctx, personID))
}

// lockedTOTP is activeTOTP with a row lock (SELECT ... FOR UPDATE) that the
// transaction holds to its end. A read that is followed by a write of the
// same factor uses it, so that two transactions never read the same state.
func lockedTOTP(ctx context.Context, q *db.Queries, personID string) (stepup.TOTP, error) {
	return factorFromRead(q.TOTPFactorOfPersonForUpdate(ctx, personID))
}

// factorFromRead turns the result of a factor read into the factor or a
// domain error.
func factorFromRead(row db.MfaTotpFactor, err error) (stepup.TOTP, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return stepup.TOTP{}, stepup.ErrNotFound
	}

	if err != nil {
		return stepup.TOTP{}, fmt.Errorf("select the factor: %w", err)
	}

	return totpFromRow(row), nil
}

// totpFromRow returns the factor of a row. The sealed bytes are a copy.
func totpFromRow(row db.MfaTotpFactor) stepup.TOTP {
	return stepup.TOTP{
		ID:           row.ID,
		PersonID:     row.PersonID,
		Sealed:       append([]byte(nil), row.Sealed...),
		Pending:      row.Pending,
		PendingUntil: codec.FromOptionalMillis(row.PendingUntilMs),
		LastStep:     row.LastStep,
		Failures:     int(row.Failures),
		LockedUntil:  codec.FromOptionalMillis(row.LockedUntilMs),
		Disabled:     row.Disabled,

		SignInFailures:    int(row.SignInFailures),
		SignInLockedUntil: codec.FromOptionalMillis(row.SignInLockedUntilMs),
	}
}

// BeginTOTPAttempt implements stepup.TOTPStore. The transaction holds the
// advisory lock of @server, so two attempts never read the same count, and
// the statement that counts adds one only for a factor that is not locked and
// not disabled, so the guard holds under READ COMMITTED too.
func (s *Store) BeginTOTPAttempt(
	ctx context.Context, personID string, at time.Time, e, lockout audit.Entry,
) (stepup.Attempt, error) {
	// Defense in depth: the service validates the person ID too; this check stays so that a new caller cannot skip it.
	if !ident.Valid(personID, maxTOTPIDLength) {
		return stepup.Attempt{}, s.recordRefusal(ctx, e, fmt.Errorf("%w: person ID", stepup.ErrInvalid))
	}

	// Defense in depth: inAuditedTx checks e too. The lockout entry is
	// appended inside the transaction, so it is checked here, before any
	// write, and it does not rely on the append to refuse it.
	if err := validServerEntry(lockout); err != nil {
		return stepup.Attempt{}, err
	}

	var (
		attempt stepup.Attempt
		refused error
	)

	err := s.inAuditedTxOf(ctx, &e, func(tx serverAuditTx) error {
		var err error

		attempt, err = beginAttempt(ctx, tx, personID, at, lockout)

		// A refusal of the lock or the disable, or of a person with no active
		// factor, wrote nothing. The transaction commits, so that e is the
		// audit record of the denial.
		if refusedAttempt(err) {
			refused = err

			return nil
		}

		return err
	})
	if err != nil {
		return stepup.Attempt{}, err
	}

	if refused != nil {
		return stepup.Attempt{}, refused
	}

	return attempt, nil
}

// refusedAttempt reports whether err is the refusal of an attempt by the lock
// or the disable of the factor, or because the person has no active factor.
func refusedAttempt(err error) bool {
	return errors.Is(err, stepup.ErrLocked) || errors.Is(err, stepup.ErrDisabled) ||
		errors.Is(err, stepup.ErrNotFound)
}

// beginAttempt checks the lock and the disable of the active factor, counts
// one failure, sets the lock and the disable that the new count calls for, and
// stores the reservation.
func beginAttempt(
	ctx context.Context, tx serverAuditTx, personID string, at time.Time, lockout audit.Entry,
) (stepup.Attempt, error) {
	q := tx.q

	// The row lock makes the read, the count and the lock one step for this
	// factor, whatever the isolation level of the transaction is.
	f, err := lockedTOTP(ctx, q, personID)
	if err != nil {
		return stepup.Attempt{}, err
	}

	if refused := attemptRefusal(f, at); refused != nil {
		return stepup.Attempt{}, refused
	}

	count, err := q.CountTOTPFailure(ctx, db.CountTOTPFailureParams{
		ID:          f.ID,
		PersonID:    personID,
		AtMs:        codec.Millis(at),
		MaxFailures: stepup.TOTPDisableLimit,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stepup.Attempt{}, lostAttempt(ctx, q, personID, at)
	}

	if err != nil {
		return stepup.Attempt{}, fmt.Errorf("count the failure: %w", err)
	}

	order := lockOrder{lockout: lockout, at: at, count: count}

	if lockErr := setAttemptLock(ctx, tx, f, &order); lockErr != nil {
		return stepup.Attempt{}, lockErr
	}

	a := stepup.Attempt{
		ID:        ident.NewID(attemptIDPrefix),
		PersonID:  personID,
		TOTPID:    f.ID,
		Count:     int(count),
		At:        at,
		ExpiresAt: at.Add(stepup.ReservationTTL),
	}

	_, err = q.InsertTOTPAttempt(ctx, db.InsertTOTPAttemptParams{
		ID:          a.ID,
		PersonID:    a.PersonID,
		TotpID:      a.TOTPID,
		Count:       count,
		AtMs:        codec.Millis(a.At),
		ExpiresAtMs: codec.Millis(a.ExpiresAt),
	})
	if err != nil {
		return stepup.Attempt{}, fmt.Errorf("store the reservation: %w", err)
	}

	return a, nil
}

// lostAttempt returns the error of an attempt whose count changed no row: the
// factor was disabled or locked, or gone, after the read. It reads the factor
// again to tell which. The factor is at its upper limit when it is neither.
func lostAttempt(ctx context.Context, q *db.Queries, personID string, at time.Time) error {
	f, err := activeTOTP(ctx, q, personID)
	if err != nil {
		return err
	}

	if refused := attemptRefusal(f, at); refused != nil {
		return refused
	}

	return stepup.ErrDisabled
}

// attemptRefusal returns the error of an attempt that the disable or the lock
// of f refuses at the time at.
func attemptRefusal(f stepup.TOTP, at time.Time) error {
	if f.Disabled {
		return stepup.ErrDisabled
	}

	if at.Before(f.LockedUntil) {
		return stepup.ErrLocked
	}

	return nil
}

// lockOrder is the count that an attempt reached, the time of the attempt and
// the entry of a lockout that the count may need.
type lockOrder struct {
	lockout audit.Entry
	at      time.Time
	count   int32
}

// setAttemptLock sets the lock when the count of o is a multiple of the lock
// limit, and the disable when it reaches the upper limit. The attempt that
// takes the count there still passes.
func setAttemptLock(ctx context.Context, tx serverAuditTx, f stepup.TOTP, o *lockOrder) error {
	locks := o.count%stepup.TOTPLockLimit == 0
	disables := o.count >= stepup.TOTPDisableLimit

	if !locks && !disables {
		return nil
	}

	until := codec.OptionalMillis(f.LockedUntil)

	if locks {
		until = codec.Millis(o.at.Add(stepup.TOTPLockDuration))
	}

	_, err := tx.q.SetTOTPLock(ctx, db.SetTOTPLockParams{
		LockedUntilMs: until,
		Disabled:      disables,
		ID:            f.ID,
		PersonID:      f.PersonID,
	})
	if err != nil {
		return fmt.Errorf("set the lock: %w", err)
	}

	if locks {
		if _, appendErr := appendServerEntry(ctx, tx, o.lockout); appendErr != nil {
			return fmt.Errorf("append the lockout entry: %w", appendErr)
		}
	}

	return nil
}

// AcceptStep implements stepup.TOTPStore. A step that is not higher consumes
// the reservation and commits that, and then returns stepup.ErrUsed. Each
// refusal of stepup.ErrNotFound, stepup.ErrExpired and stepup.ErrUsed commits
// the refusal entry, and then returns the refusal. stepup.ErrDisabled appends
// no entry.
func (s *Store) AcceptStep(ctx context.Context, a stepup.Attempt, step int64, at time.Time, refusal audit.Entry) error {
	// Defense in depth: the refusal entry is appended inside the transaction,
	// so it is checked here, before any write, and it does not rely on the
	// append to refuse it.
	if err := validServerEntry(refusal); err != nil {
		return err
	}

	var refusedErr error

	err := runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		err := acceptStepInTx(ctx, tx.q, a, step, at)
		if !refusedStep(err) {
			return err
		}

		refusedErr = err

		if _, appendErr := appendServerEntry(ctx, tx, refusal); appendErr != nil {
			return fmt.Errorf("append the refusal entry: %w", appendErr)
		}

		return nil
	})
	if err != nil {
		return err
	}

	return refusedErr
}

// refusedStep reports whether err is a refusal of AcceptStep that the store
// records with a refusal entry. stepup.ErrDisabled is not one of them. Each
// other error rolls the transaction back.
func refusedStep(err error) bool {
	return errors.Is(err, stepup.ErrNotFound) || errors.Is(err, stepup.ErrExpired) ||
		errors.Is(err, stepup.ErrUsed)
}

// acceptStepInTx checks and consumes the reservation a and accepts the step.
// A step that is not higher keeps the consumed reservation and returns
// stepup.ErrUsed, so the caller must commit for it.
func acceptStepInTx(ctx context.Context, q *db.Queries, a stepup.Attempt, step int64, at time.Time) error {
	if err := checkReservation(ctx, q, a, at); err != nil {
		return err
	}

	// The conditional update is the use: of two calls at the same time
	// with one reservation, the second finds no row and gets ErrUsed.
	n, err := q.ConsumeTOTPAttempt(ctx, db.ConsumeTOTPAttemptParams{AtMs: codec.Millis(at), ID: a.ID})
	if err != nil {
		return fmt.Errorf("consume the reservation: %w", err)
	}

	if n == 0 {
		return stepup.ErrUsed
	}

	n, err = q.AcceptTOTPStep(ctx, db.AcceptTOTPStepParams{
		Step: step, ID: a.TOTPID, PersonID: a.PersonID, AttemptID: a.ID, DisableLimit: stepup.TOTPDisableLimit,
	})
	if err != nil {
		return fmt.Errorf("accept the step: %w", err)
	}

	if n == 0 {
		return stepup.ErrUsed
	}

	return nil
}

// checkReservation compares a with the record that BeginTOTPAttempt stored,
// and returns the errors of AcceptStep that come before the step, in their
// order.
//
// Defense in depth: the service passes the value that BeginTOTPAttempt
// returned. This check stays so that a forged value, or a value of a person
// or a factor that is gone, never consumes or changes anything, and it does
// not rely on the service.
func checkReservation(ctx context.Context, q *db.Queries, a stepup.Attempt, at time.Time) error {
	row, err := q.TOTPAttemptByID(ctx, a.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return stepup.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select the reservation: %w", err)
	}

	// Defense in depth: the service passes the value that BeginTOTPAttempt
	// returned; this check stays so that a forged count or time never
	// consumes a stored reservation, without help from the service.
	if !sameReservation(row, a) {
		return stepup.ErrNotFound
	}

	f, err := activeTOTP(ctx, q, a.PersonID)
	if err != nil {
		return err
	}

	// Defense in depth: a replace or a reset deletes the reservations of the
	// earlier factor; this check stays so that a stored reservation of a
	// factor that is not active is refused even when that delete is missed.
	if f.ID != a.TOTPID {
		return stepup.ErrNotFound
	}

	// A disable comes from the attempt that reached the upper limit, and only
	// that attempt may still accept a good code. A reservation of an earlier
	// count that arrives after the disable must not set disabled to 0 again.
	//
	// Defense in depth: the query of the accept refuses a stale reservation of
	// a disabled factor too; this check stays so that the error is ErrDisabled
	// and so that a change of the query cannot skip it.
	if f.Disabled && a.Count < stepup.TOTPDisableLimit {
		return stepup.ErrDisabled
	}

	switch {
	case row.ConsumedAtMs.Valid:
		return stepup.ErrUsed
	case codec.Millis(at) >= row.ExpiresAtMs:
		return stepup.ErrExpired
	default:
		return nil
	}
}

// sameReservation reports whether a holds the values of the stored row.
//
// Defense in depth: the accept queries match the reservation by its ID, and
// the service passes the value that BeginTOTPAttempt returned. This check
// stays so that a copy of a live reservation with a changed count, time,
// expiry or factor ID is refused, and it does not rely on the queries or on
// the service.
func sameReservation(row db.MfaTotpAttempt, a stepup.Attempt) bool {
	return row.PersonID == a.PersonID && row.TotpID == a.TOTPID && int(row.Count) == a.Count &&
		row.AtMs == codec.Millis(a.At) && row.ExpiresAtMs == codec.Millis(a.ExpiresAt)
}

// AcceptSignInStep implements stepup.TOTPStore. It takes no reservation and
// changes no step-up failure count, lock or disable. A step that it refuses
// (stepup.ErrNotFound, stepup.ErrDisabled, stepup.ErrLocked or
// stepup.ErrUsed) commits the refusal entry, and then returns the refusal.
// The conditional update is the use: of two calls at the same time with one
// step, the second finds no row and gets stepup.ErrUsed.
func (s *Store) AcceptSignInStep(ctx context.Context, st stepup.SignInStep, refusal audit.Entry) error {
	if err := checkTOTPRef(st.PersonID, st.TOTPID); err != nil {
		return s.recordRefusal(ctx, refusal, err)
	}

	// Defense in depth: the refusal entry is appended inside the transaction,
	// so it is checked here, before any write, and it does not rely on the
	// append to refuse it.
	if err := validServerEntry(refusal); err != nil {
		return err
	}

	var refusedErr error

	err := runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		n, err := tx.q.AcceptTOTPSignInStep(ctx, db.AcceptTOTPSignInStepParams{
			Step:     st.Step,
			ID:       st.TOTPID,
			PersonID: st.PersonID,
			AtMs:     codec.Millis(st.At),
		})
		if err != nil {
			return fmt.Errorf("accept the sign-in step: %w", err)
		}

		if n == 1 {
			return nil
		}

		refused := signInRefusal(ctx, tx.q, st)
		if !refusedSignIn(refused) {
			return refused
		}

		refusedErr = refused

		if _, appendErr := appendServerEntry(ctx, tx, refusal); appendErr != nil {
			return fmt.Errorf("append the refusal entry: %w", appendErr)
		}

		return nil
	})
	if err != nil {
		return err
	}

	return refusedErr
}

// refusedSignIn reports whether err is a refusal of a sign-in step or of a
// failed sign-in check that the store records with a refusal entry. Each
// other error rolls the transaction back.
func refusedSignIn(err error) bool {
	return errors.Is(err, stepup.ErrNotFound) || errors.Is(err, stepup.ErrDisabled) ||
		errors.Is(err, stepup.ErrLocked) || errors.Is(err, stepup.ErrUsed)
}

// signInRefusal returns the error of a sign-in step that changed no row, in
// the order of the port: no active factor, the disable, the sign-in lock, a
// step that is not higher.
func signInRefusal(ctx context.Context, q *db.Queries, st stepup.SignInStep) error {
	f, err := activeTOTP(ctx, q, st.PersonID)
	if err != nil {
		return err
	}

	switch {
	case f.ID != st.TOTPID:
		return stepup.ErrNotFound
	case f.Disabled:
		return stepup.ErrDisabled
	case st.At.Before(f.SignInLockedUntil):
		return stepup.ErrLocked
	default:
		return stepup.ErrUsed
	}
}

// FailSignInStep implements stepup.TOTPStore. It counts on the sign-in
// columns only. The statement that counts adds one only for a factor whose
// sign-in lock does not hold, so the guard holds under READ COMMITTED too.
func (s *Store) FailSignInStep(ctx context.Context, f stepup.SignInFailure, lockout, refusal audit.Entry) error {
	if err := checkTOTPRef(f.PersonID, f.TOTPID); err != nil {
		return s.recordRefusal(ctx, refusal, err)
	}

	// Defense in depth: the lockout and the refusal entry are appended inside
	// the transaction, so they are checked here, before any write, and they do
	// not rely on the append to refuse them.
	if err := validServerEntry(lockout); err != nil {
		return err
	}

	if err := validServerEntry(refusal); err != nil {
		return err
	}

	var refusedErr error

	err := runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		err := countSignInFailure(ctx, tx, f, lockout, refusal)
		if refused, ok := errors.AsType[signInRefusalError](err); ok {
			refusedErr = refused.refusal

			return nil
		}

		return err
	})
	if err != nil {
		return err
	}

	return refusedErr
}

// signInRefusalError is a refusal of a failed sign-in check whose refusal
// entry is appended. The transaction commits for it, so that the record of
// the denial stays, and FailSignInStep returns the refusal after the commit.
type signInRefusalError struct {
	refusal error
}

func (e signInRefusalError) Error() string { return e.refusal.Error() }

func (e signInRefusalError) Unwrap() error { return e.refusal }

// countSignInFailure counts the failed check f, and sets the sign-in lock and
// appends lockout at the limit. When the store refuses f (stepup.ErrLocked or
// stepup.ErrNotFound), it appends refusal and returns a signInRefusalError.
// Each other error rolls the transaction back.
func countSignInFailure(
	ctx context.Context, tx serverAuditTx, f stepup.SignInFailure, lockout, refusal audit.Entry,
) error {
	count, err := tx.q.CountTOTPSignInFailure(ctx, db.CountTOTPSignInFailureParams{
		ID:          f.TOTPID,
		PersonID:    f.PersonID,
		AtMs:        codec.Millis(f.At),
		MaxFailures: stepup.TOTPSignInMaxFailures,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return refuseSignInCheck(ctx, tx, f, refusal)
	}

	if err != nil {
		return fmt.Errorf("count the sign-in failure: %w", err)
	}

	if count != stepup.TOTPSignInMaxFailures {
		return nil
	}

	_, err = tx.q.SetTOTPSignInLock(ctx, db.SetTOTPSignInLockParams{
		SignInLockedUntilMs: codec.Millis(f.At.Add(stepup.TOTPLockDuration)),
		ID:                  f.TOTPID,
		PersonID:            f.PersonID,
	})
	if err != nil {
		return fmt.Errorf("set the sign-in lock: %w", err)
	}

	if _, appendErr := appendServerEntry(ctx, tx, lockout); appendErr != nil {
		return fmt.Errorf("append the lockout entry: %w", appendErr)
	}

	return nil
}

// refuseSignInCheck handles a failed check whose count changed no row. When
// the factor is not active or the sign-in lock holds, it appends refusal as
// the record of the denial and returns a signInRefusalError. Otherwise it
// returns the error of lostSignInCheck.
func refuseSignInCheck(ctx context.Context, tx serverAuditTx, f stepup.SignInFailure, refusal audit.Entry) error {
	lost := lostSignInCheck(ctx, tx.q, f)
	if !errors.Is(lost, stepup.ErrLocked) && !errors.Is(lost, stepup.ErrNotFound) {
		return lost
	}

	if _, appendErr := appendServerEntry(ctx, tx, refusal); appendErr != nil {
		return fmt.Errorf("append the refusal entry: %w", appendErr)
	}

	return signInRefusalError{refusal: lost}
}

// lostSignInCheck returns the error of a failed check whose count changed no
// row: the factor is not the active factor, or the sign-in lock holds.
func lostSignInCheck(ctx context.Context, q *db.Queries, sf stepup.SignInFailure) error {
	f, err := activeTOTP(ctx, q, sf.PersonID)
	if err != nil {
		return err
	}

	if f.ID != sf.TOTPID {
		return stepup.ErrNotFound
	}

	if sf.At.Before(f.SignInLockedUntil) {
		return stepup.ErrLocked
	}

	return fmt.Errorf("count the sign-in failure of %s: %w", sf.TOTPID, errSignInCountLost)
}

// ResetTOTP implements stepup.TOTPStore. It revokes no credential, because
// the store keeps no step-up credential.
func (s *Store) ResetTOTP(ctx context.Context, personID string, e audit.Entry) error {
	// Defense in depth: the service validates the person ID too; this check stays so that a new caller cannot skip it.
	if !ident.Valid(personID, maxTOTPIDLength) {
		return s.recordRefusal(ctx, e, fmt.Errorf("%w: person ID", stepup.ErrInvalid))
	}

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		if _, err := q.DeleteTOTPFactorsOfPerson(ctx, personID); err != nil {
			return fmt.Errorf("delete the factors: %w", err)
		}

		return nil
	})
}
