package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/generationstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

var _ stepup.TOTPStore = (*Store)(nil)

const (
	totpFactorPrefix  = "tot-"
	totpAttemptPrefix = "tra-"
	totpIDMax         = 128
	totpSealedMax     = 4096
)

// errTOTPFactorGone marks a confirm whose pending factor vanished before the
// activation. The transaction rolls back the delete of the active factor.
var errTOTPFactorGone = errors.New("the pending TOTP factor is gone")

// EnrollTOTP implements stepup.TOTPStore.
func (s *Store) EnrollTOTP(ctx context.Context, f stepup.TOTP, e, refusalEntry audit.Entry) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inPersonAuditedTx(
		ctx,
		f.PersonID,
		stepup.ErrInvalid,
		&personEntries{success: e, denial: refusalEntry, before: nil},
		func(q *db.Queries) error {
			// Defense in depth: the service builds the factor. This check does
			// not rely on it, so that a new caller cannot store an active
			// factor, a counter or a lock through the enroll.
			if err := checkNewTOTP(f); err != nil {
				return refusal{err}
			}

			// Defense in depth: the service refuses a break-glass account too, and
			// a disabled person has no session. This check does not rely on them.
			if err := requireEnrollable(ctx, q, f.PersonID); err != nil {
				return totpRefusal(err)
			}

			_, err := q.GetTOTPFactor(ctx, f.ID)
			switch {
			case err == nil:
				return refusal{fmt.Errorf("%w: the factor ID is in use", stepup.ErrInvalid)}
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("select TOTP factor: %w", err)
			}

			if _, err = q.DeletePendingTOTPFactor(ctx, f.PersonID); err != nil {
				return fmt.Errorf("delete pending TOTP factor: %w", err)
			}

			err = q.CreateTOTPFactor(ctx, db.CreateTOTPFactorParams{
				ID:             f.ID,
				PersonID:       f.PersonID,
				Sealed:         f.Sealed,
				Pending:        true,
				PendingUntilMs: codec.Millis(f.PendingUntil),
				LastStep:       0,
				Failures:       0,
				LockedUntilMs:  0,
				Disabled:       false,
			})
			if err != nil {
				return fmt.Errorf("insert TOTP factor: %w", err)
			}

			return nil
		},
	)
}

// checkNewTOTP returns stepup.ErrInvalid unless f is a new pending factor
// with no counter, lock or disable.
func checkNewTOTP(f stepup.TOTP) error {
	switch {
	case !strings.HasPrefix(f.ID, totpFactorPrefix) || !ident.Valid(f.ID, totpIDMax):
		return fmt.Errorf("%w: the factor ID is not valid", stepup.ErrInvalid)
	case !ident.Valid(f.PersonID, totpIDMax):
		return fmt.Errorf("%w: the person ID is not valid", stepup.ErrInvalid)
	case len(f.Sealed) == 0 || len(f.Sealed) > totpSealedMax:
		return fmt.Errorf("%w: the sealed secret has %d bytes", stepup.ErrInvalid, len(f.Sealed))
	case !f.Pending || f.PendingUntil.IsZero():
		return fmt.Errorf("%w: the factor is not pending", stepup.ErrInvalid)
	// Defense in depth: the service builds a new factor without a counter, a
	// lock or a disable. This check stays so that a new caller cannot store
	// one.
	case f.LastStep != 0 || f.Failures != 0 || !f.LockedUntil.IsZero() || f.Disabled:
		return fmt.Errorf("%w: a new factor holds a counter, a lock or a disable", stepup.ErrInvalid)
	}

	return nil
}

// refusal marks an error that the transaction commits together with its
// refusal entry. Any other error rolls the transaction back.
type refusal struct{ err error }

func (r refusal) Error() string { return r.err.Error() }
func (r refusal) Unwrap() error { return r.err }

// inRefusingTx runs fn in one transaction. When fn returns a refusal, the
// transaction commits what fn changed and the entry refusalEntry, and the
// call returns the error of the refusal. Any other error of fn rolls back
// everything.
func (s *Store) inRefusingTx(ctx context.Context, refusalEntry audit.Entry, fn func(q *db.Queries) error) error {
	var refused error

	err := s.inTx(ctx, func(q *db.Queries) error {
		fnErr := fn(q)

		if r, ok := errors.AsType[refusal](fnErr); ok {
			refused = r.err

			return appendEntryIn(ctx, q, refusalEntry)
		}

		return fnErr
	})
	if err != nil {
		return err
	}

	return refused
}

// ConfirmTOTP implements stepup.TOTPStore. A refusal commits the entry
// refusalEntry.
func (s *Store) ConfirmTOTP(
	ctx context.Context, c stepup.TOTPConfirm, e, refusalEntry audit.Entry,
) (uint64, error) {
	if err := validServerEntry(e); err != nil {
		return 0, err
	}

	if err := validServerEntry(refusalEntry); err != nil {
		return 0, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var generation uint64

	err := s.inRefusingTx(ctx, refusalEntry, func(q *db.Queries) error {
		if err := confirmTOTPIn(ctx, q, c); err != nil {
			return err
		}

		change := &stepup.FactorChange{Entry: e, Cause: stepup.FactorAdded}
		if err := endCodeOfFactor(ctx, q, c.PersonID, change); err != nil {
			return err
		}

		if err := appendEntryIn(ctx, q, e); err != nil {
			return err
		}

		// A generation that changed is not a refusal: it rolls the activation
		// back too.
		g, err := bumpFor(ctx, q, generationstore.Request{
			ID: c.PersonID, Cause: session.BumpFactor, Expected: c.Generation,
		}, &e)
		generation = g

		return err
	})
	if err != nil {
		return 0, err
	}

	return generation, nil
}

// totpRefusal returns err with stepup.ErrInvalid when err is a refusal.
func totpRefusal(err error) error {
	if r, ok := errors.AsType[refusal](err); ok {
		return refusal{fmt.Errorf("%w: %w", stepup.ErrInvalid, r.err)}
	}

	return err
}

// endCodeOfFactor deletes the open enrollment code of the person personID, who
// changes a factor, and records the change that ended the code.
func endCodeOfFactor(
	ctx context.Context,
	q *db.Queries,
	personID string,
	change *stepup.FactorChange,
) error {
	var ended personEntries

	err := endEnrollmentCode(ctx, q, personID, &ended, func(old mfa.EnrollmentCode) audit.Entry {
		return change.EnrollmentCodeEnded(old.ID)
	})
	if err != nil {
		return err
	}

	for i := range ended.before {
		if err := appendEntryIn(ctx, q, ended.before[i]); err != nil {
			return err
		}
	}

	return nil
}

// confirmTOTPIn activates the pending factor of c in the transaction of q. It
// returns a refusal for a step below 1, and for a factor that does not exist,
// is not the pending factor, or expired at the time of c.
func confirmTOTPIn(ctx context.Context, q *db.Queries, c stepup.TOTPConfirm) error {
	// Defense in depth: the service passes the step that its check returned.
	// This check stays so that a caller with no checked code activates nothing.
	if c.Step < 1 {
		return refusal{fmt.Errorf("%w: the step %d", stepup.ErrInvalid, c.Step)}
	}

	f, err := q.GetPendingTOTPFactor(ctx, c.PersonID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && f.ID != c.ID) {
		return refusal{stepup.ErrNotFound}
	}

	if err != nil {
		return fmt.Errorf("select pending TOTP factor: %w", err)
	}

	// Defense in depth: the service and the enroll refuse a break-glass account
	// and the demo person too, and a disabled person has no session. This check
	// does not rely on them.
	if enrollErr := requireEnrollable(ctx, q, c.PersonID); enrollErr != nil {
		return totpRefusal(enrollErr)
	}

	if f.PendingUntilMs < codec.Millis(c.At) {
		return refusal{stepup.ErrExpired}
	}

	if _, delErr := q.DeleteActiveTOTPFactor(ctx, c.PersonID); delErr != nil {
		return fmt.Errorf("delete active TOTP factor: %w", delErr)
	}

	n, err := q.ActivateTOTPFactor(ctx, db.ActivateTOTPFactorParams{Step: c.Step, ID: c.ID, PersonID: c.PersonID})
	if err != nil {
		return fmt.Errorf("activate TOTP factor: %w", err)
	}

	if n != 1 {
		return fmt.Errorf("%w: %d rows, want 1", errTOTPFactorGone, n)
	}

	return nil
}

// PendingTOTP implements stepup.TOTPStore.
func (s *Store) PendingTOTP(ctx context.Context, personID string) (stepup.TOTP, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	r, err := s.queries.GetPendingTOTPFactor(ctx, personID)
	if errors.Is(err, sql.ErrNoRows) {
		return stepup.TOTP{}, stepup.ErrNotFound
	}

	if err != nil {
		return stepup.TOTP{}, fmt.Errorf("select pending TOTP factor: %w", err)
	}

	return totpOf(r), nil
}

// TOTP implements stepup.TOTPStore.
func (s *Store) TOTP(ctx context.Context, personID string) (stepup.TOTP, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	r, err := s.queries.GetActiveTOTPFactor(ctx, personID)
	if errors.Is(err, sql.ErrNoRows) {
		return stepup.TOTP{}, stepup.ErrNotFound
	}

	if err != nil {
		return stepup.TOTP{}, fmt.Errorf("select active TOTP factor: %w", err)
	}

	return totpOf(r), nil
}

func totpOf(r db.MfaTotpFactor) stepup.TOTP {
	f := stepup.TOTP{
		ID:           r.ID,
		PersonID:     r.PersonID,
		Sealed:       r.Sealed,
		Pending:      r.Pending,
		PendingUntil: time.Time{},
		LastStep:     r.LastStep,
		Failures:     int(r.Failures),
		LockedUntil:  time.Time{},
		Disabled:     r.Disabled,
	}

	if r.PendingUntilMs != 0 {
		f.PendingUntil = codec.FromMillis(r.PendingUntilMs)
	}

	if r.LockedUntilMs != 0 {
		f.LockedUntil = codec.FromMillis(r.LockedUntilMs)
	}

	return f
}

// totpBegin holds the arguments of one BeginTOTPAttempt call.
type totpBegin struct {
	personID string
	at       time.Time
	entry    audit.Entry
	lockout  audit.Entry
}

// BeginTOTPAttempt implements stepup.TOTPStore.
func (s *Store) BeginTOTPAttempt(
	ctx context.Context, personID string, at time.Time, e, lockout audit.Entry,
) (stepup.Attempt, error) {
	if err := validServerEntry(e); err != nil {
		return stepup.Attempt{}, err
	}

	if err := validServerEntry(lockout); err != nil {
		return stepup.Attempt{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	b := &totpBegin{personID: personID, at: at, entry: e, lockout: lockout}

	var attempt stepup.Attempt

	err := s.inRefusingTx(ctx, e, func(q *db.Queries) error {
		var err error

		attempt, err = b.run(ctx, q)

		return err
	})
	if err != nil {
		return stepup.Attempt{}, err
	}

	return attempt, nil
}

// run counts the failure and records the reservation. A refusal counts
// nothing.
func (b *totpBegin) run(ctx context.Context, q *db.Queries) (stepup.Attempt, error) {
	if !ident.Valid(b.personID, totpIDMax) {
		return stepup.Attempt{}, refusal{fmt.Errorf("%w: the person ID is not valid", stepup.ErrInvalid)}
	}

	atMs := codec.Millis(b.at)

	f, err := q.ReserveTOTPAttempt(ctx, db.ReserveTOTPAttemptParams{PersonID: b.personID, AtMs: atMs})
	if errors.Is(err, sql.ErrNoRows) {
		return stepup.Attempt{}, beginRefusal(ctx, q, b.personID)
	}

	if err != nil {
		return stepup.Attempt{}, fmt.Errorf("count TOTP failure: %w", err)
	}

	if limitErr := b.limits(ctx, q, f); limitErr != nil {
		return stepup.Attempt{}, limitErr
	}

	a := stepup.Attempt{
		ID:        ident.NewID(totpAttemptPrefix),
		PersonID:  b.personID,
		TOTPID:    f.ID,
		Count:     int(f.Failures),
		At:        codec.FromMillis(atMs),
		ExpiresAt: codec.FromMillis(codec.Millis(b.at.Add(stepup.ReservationTTL))),
	}

	err = q.CreateTOTPAttempt(ctx, db.CreateTOTPAttemptParams{
		ID:          a.ID,
		PersonID:    a.PersonID,
		TotpID:      a.TOTPID,
		Count:       f.Failures,
		AtMs:        atMs,
		ExpiresAtMs: codec.Millis(a.ExpiresAt),
	})
	if err != nil {
		return stepup.Attempt{}, fmt.Errorf("insert TOTP attempt: %w", err)
	}

	if err := appendEntryIn(ctx, q, b.entry); err != nil {
		return stepup.Attempt{}, err
	}

	return a, nil
}

// limits sets the lock at each multiple of the lock limit, with its lockout
// entry, and the disable at the upper limit. The attempt that sets the lock
// passes and its reservation stays valid. The attempt that sets the disable
// passes too, but its reservation is refused, because a disable is final.
func (b *totpBegin) limits(ctx context.Context, q *db.Queries, f db.MfaTotpFactor) error {
	if f.Failures%stepup.TOTPLockLimit == 0 {
		until := codec.Millis(b.at.Add(stepup.TOTPLockDuration))

		if _, err := q.LockTOTPFactor(ctx, db.LockTOTPFactorParams{UntilMs: until, ID: f.ID}); err != nil {
			return fmt.Errorf("lock TOTP factor: %w", err)
		}

		if err := appendEntryIn(ctx, q, b.lockout); err != nil {
			return err
		}
	}

	if f.Failures >= stepup.TOTPDisableLimit {
		if _, err := q.DisableTOTPFactor(ctx, f.ID); err != nil {
			return fmt.Errorf("disable TOTP factor: %w", err)
		}
	}

	return nil
}

// beginRefusal returns the refusal that tells why ReserveTOTPAttempt counted
// nothing for personID.
func beginRefusal(ctx context.Context, q *db.Queries, personID string) error {
	f, err := q.GetActiveTOTPFactor(ctx, personID)
	if errors.Is(err, sql.ErrNoRows) {
		return refusal{stepup.ErrNotFound}
	}

	if err != nil {
		return fmt.Errorf("select active TOTP factor: %w", err)
	}

	if f.Disabled {
		return refusal{stepup.ErrDisabled}
	}

	return refusal{stepup.ErrLocked}
}

// AcceptStep implements stepup.TOTPStore.
func (s *Store) AcceptStep(ctx context.Context, a stepup.Attempt, step int64, at time.Time, e audit.Entry) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inRefusingTx(ctx, e, func(q *db.Queries) error {
		return acceptStepIn(ctx, q, a, step, at)
	})
}

// reservedFactor returns the stored record of the reservation a and the
// factor that it names. A refusal means that the reservation is not valid.
func reservedFactor(ctx context.Context, q *db.Queries, a stepup.Attempt) (db.MfaTotpAttempt, db.MfaTotpFactor, error) {
	if !ident.Valid(a.PersonID, totpIDMax) || !ident.Valid(a.TOTPID, totpIDMax) {
		return db.MfaTotpAttempt{}, db.MfaTotpFactor{},
			refusal{fmt.Errorf("%w: an ID of the reservation is not valid", stepup.ErrInvalid)}
	}

	rec, err := q.GetTOTPAttempt(ctx, a.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.MfaTotpAttempt{}, db.MfaTotpFactor{}, refusal{stepup.ErrNotFound}
	}

	if err != nil {
		return db.MfaTotpAttempt{}, db.MfaTotpFactor{}, fmt.Errorf("select TOTP attempt: %w", err)
	}

	if !sameAttempt(rec, a) {
		return db.MfaTotpAttempt{}, db.MfaTotpFactor{}, refusal{stepup.ErrNotFound}
	}

	f, err := q.GetTOTPFactor(ctx, a.TOTPID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (f.Pending || f.PersonID != a.PersonID)) {
		return db.MfaTotpAttempt{}, db.MfaTotpFactor{}, refusal{stepup.ErrNotFound}
	}

	if err != nil {
		return db.MfaTotpAttempt{}, db.MfaTotpFactor{}, fmt.Errorf("select TOTP factor: %w", err)
	}

	return rec, f, nil
}

// acceptStepIn applies the rules of AcceptStep in the transaction of q. A
// refusal commits with what the function changed before it, so that a
// consumed reservation stays consumed.
func acceptStepIn(ctx context.Context, q *db.Queries, a stepup.Attempt, step int64, at time.Time) error {
	rec, f, err := reservedFactor(ctx, q, a)
	if err != nil {
		return err
	}

	atMs := codec.Millis(at)

	// A disabled factor comes first: any reservation of it returns ErrDisabled
	// and consumes nothing, whatever its state.
	switch {
	case f.Disabled:
		return refusal{stepup.ErrDisabled}
	case rec.ConsumedAtMs.Valid:
		return refusal{stepup.ErrUsed}
	case rec.ExpiresAtMs <= atMs:
		return refusal{stepup.ErrExpired}
	// Defense in depth: AcceptTOTPStep also refuses an equal or lower step.
	// This check stays so that a new caller cannot replay a step.
	case step <= f.LastStep:
		return consumeThenRefuse(ctx, q, a.ID, atMs)
	}

	if consumeErr := consumeAttempt(ctx, q, a.ID, atMs); consumeErr != nil {
		return consumeErr
	}

	n, err := q.AcceptTOTPStep(ctx, db.AcceptTOTPStepParams{Step: step, ID: f.ID})
	if err != nil {
		return fmt.Errorf("accept TOTP step: %w", err)
	}

	if n != 1 {
		return refusal{stepup.ErrUsed}
	}

	return nil
}

// consumeThenRefuse consumes the reservation id and refuses with ErrUsed:
// a step that is not higher keeps the failure count of the attempt.
func consumeThenRefuse(ctx context.Context, q *db.Queries, id string, atMs int64) error {
	if err := consumeAttempt(ctx, q, id, atMs); err != nil {
		return err
	}

	return refusal{stepup.ErrUsed}
}

// sameAttempt reports whether the reservation a equals the stored record rec.
func sameAttempt(rec db.MfaTotpAttempt, a stepup.Attempt) bool {
	return rec.ID == a.ID && rec.PersonID == a.PersonID && rec.TotpID == a.TOTPID &&
		rec.Count == int64(a.Count) && a.At.Equal(codec.FromMillis(rec.AtMs)) &&
		a.ExpiresAt.Equal(codec.FromMillis(rec.ExpiresAtMs))
}

func consumeAttempt(ctx context.Context, q *db.Queries, id string, atMs int64) error {
	n, err := q.ConsumeTOTPAttempt(ctx, db.ConsumeTOTPAttemptParams{
		AtMs: sql.NullInt64{Int64: atMs, Valid: true},
		ID:   id,
	})
	if err != nil {
		return fmt.Errorf("consume TOTP attempt: %w", err)
	}

	if n != 1 {
		return refusal{stepup.ErrUsed}
	}

	return nil
}

// signInCheck holds the arguments of a sign-in call on one factor.
type signInCheck struct {
	personID string
	totpID   string
	at       time.Time
}

// locked reports whether the sign-in lock of f holds at c.at.
func (c signInCheck) locked(f db.MfaTotpFactor) bool {
	return f.SignInLockedUntilMs > codec.Millis(c.at)
}

// factor returns the active factor of the check. A refusal tells why a
// sign-in check cannot run on it.
func (c signInCheck) factor(ctx context.Context, q *db.Queries) (db.MfaTotpFactor, error) {
	if !ident.Valid(c.personID, totpIDMax) || !ident.Valid(c.totpID, totpIDMax) {
		return db.MfaTotpFactor{}, refusal{fmt.Errorf("%w: an ID is not valid", stepup.ErrInvalid)}
	}

	f, err := q.GetActiveTOTPFactor(ctx, c.personID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && f.ID != c.totpID) {
		return db.MfaTotpFactor{}, refusal{stepup.ErrNotFound}
	}

	if err != nil {
		return db.MfaTotpFactor{}, fmt.Errorf("select active TOTP factor: %w", err)
	}

	return f, nil
}

// AcceptSignInStep implements stepup.TOTPStore.
func (s *Store) AcceptSignInStep(
	ctx context.Context, r stepup.TOTPRef, step int64, at time.Time, e audit.Entry,
) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	c := signInCheck{personID: r.PersonID, totpID: r.ID, at: at}

	return s.inRefusingTx(ctx, e, func(q *db.Queries) error {
		f, err := c.factor(ctx, q)
		if err != nil {
			return err
		}

		// Defense in depth: AcceptTOTPSignInStep also refuses a disabled
		// factor. This check stays so that a new caller cannot accept a step
		// on one.
		if f.Disabled {
			return refusal{stepup.ErrDisabled}
		}

		// Defense in depth: AcceptTOTPSignInStep also refuses a step during
		// the sign-in lock. This check stays so that a new caller cannot
		// bypass the lock.
		if c.locked(f) {
			return refusal{stepup.ErrLocked}
		}

		n, err := q.AcceptTOTPSignInStep(ctx, db.AcceptTOTPSignInStepParams{
			Step: step, ID: f.ID, AtMs: codec.Millis(at),
		})
		if err != nil {
			return fmt.Errorf("accept TOTP sign-in step: %w", err)
		}

		if n != 1 {
			return refusal{stepup.ErrUsed}
		}

		return nil
	})
}

// FailSignInStep implements stepup.TOTPStore.
func (s *Store) FailSignInStep(
	ctx context.Context, r stepup.TOTPRef, at time.Time, e, lockout audit.Entry,
) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	if err := validServerEntry(lockout); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	c := signInCheck{personID: r.PersonID, totpID: r.ID, at: at}

	return s.inRefusingTx(ctx, e, func(q *db.Queries) error {
		f, err := c.factor(ctx, q)
		if err != nil {
			return err
		}

		// Defense in depth: FailTOTPSignIn also refuses a count during the
		// sign-in lock. This check stays so that a new caller cannot
		// bypass the lock.
		if c.locked(f) {
			return refusal{stepup.ErrLocked}
		}

		count, err := countSignInFailure(ctx, q, f.ID, at, e)
		if err != nil {
			return err
		}

		if count < stepup.TOTPSignInMaxFailures {
			return nil
		}

		until := codec.Millis(at.Add(stepup.TOTPLockDuration))

		if _, err := q.LockTOTPSignIn(ctx, db.LockTOTPSignInParams{UntilMs: until, ID: f.ID}); err != nil {
			return fmt.Errorf("lock TOTP sign-in: %w", err)
		}

		return appendEntryIn(ctx, q, lockout)
	})
}

// countSignInFailure counts one wrong sign-in code on the factor id and
// stores the refusal entry e in the same transaction, because a wrong code is
// a denial. It returns a refusal of ErrLocked when the SQL lock condition
// holds.
func countSignInFailure(
	ctx context.Context, q *db.Queries, id string, at time.Time, e audit.Entry,
) (int64, error) {
	count, err := q.FailTOTPSignIn(ctx, db.FailTOTPSignInParams{ID: id, AtMs: codec.Millis(at)})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, refusal{stepup.ErrLocked}
	}

	if err != nil {
		return 0, fmt.Errorf("count TOTP sign-in failure: %w", err)
	}

	if err := appendEntryIn(ctx, q, e); err != nil {
		return 0, err
	}

	return count, nil
}

// RemoveTOTP implements stepup.TOTPStore. A refusal commits the entry
// refusalEntry.
func (s *Store) RemoveTOTP(
	ctx context.Context, r stepup.TOTPRemoval, e, refusalEntry audit.Entry,
) (uint64, error) {
	if err := validServerEntry(e); err != nil {
		return 0, err
	}

	if err := validServerEntry(refusalEntry); err != nil {
		return 0, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var generation uint64

	err := s.inRefusingTx(ctx, refusalEntry, func(q *db.Queries) error {
		// Defense in depth: the handler and the service check the ID too. This
		// check stays so that a new caller cannot skip it.
		if !ident.Valid(r.PersonID, totpIDMax) || !ident.Valid(r.ID, totpIDMax) {
			return refusal{fmt.Errorf("%w: an ID is not valid", stepup.ErrInvalid)}
		}

		n, err := q.DeleteTOTPFactor(ctx, db.DeleteTOTPFactorParams{PersonID: r.PersonID, ID: r.ID})
		if err != nil {
			return fmt.Errorf("delete TOTP factor: %w", err)
		}

		if n != 1 {
			return refusal{stepup.ErrNotFound}
		}

		change := &stepup.FactorChange{Entry: e, Cause: stepup.FactorRemoved}
		if endErr := endCodeOfFactor(ctx, q, r.PersonID, change); endErr != nil {
			return endErr
		}

		if entryErr := appendEntryIn(ctx, q, e); entryErr != nil {
			return entryErr
		}

		// A generation that changed is not a refusal: it rolls the delete back
		// too.
		generation, err = bumpFor(ctx, q, generationstore.Request{
			ID: r.PersonID, Cause: session.BumpFactor, Expected: r.Generation,
		}, &e)

		return err
	})
	if err != nil {
		return 0, err
	}

	return generation, nil
}

// ResetTOTP implements stepup.TOTPStore.
func (s *Store) ResetTOTP(ctx context.Context, personID string, e, refusalEntry audit.Entry) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	if err := validServerEntry(refusalEntry); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inRefusingTx(ctx, refusalEntry, func(q *db.Queries) error {
		if !ident.Valid(personID, totpIDMax) {
			return refusal{fmt.Errorf("%w: the person ID is not valid", stepup.ErrInvalid)}
		}

		if _, err := q.DeleteActiveTOTPFactor(ctx, personID); err != nil {
			return fmt.Errorf("delete active TOTP factor: %w", err)
		}

		if _, err := q.DeletePendingTOTPFactor(ctx, personID); err != nil {
			return fmt.Errorf("delete pending TOTP factor: %w", err)
		}

		return appendEntryIn(ctx, q, e)
	})
}
