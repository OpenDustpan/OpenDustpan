package stepuptest

import (
	"bytes"
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// newPerson creates a person without a factor.
func newPerson(t *testing.T, s TOTPStore, id string) {
	t.Helper()
	mustTOTPPrincipal(t, s, totpPrincipalOf(id, "user-"+id, principal.KindPerson))
}

func testEnrollSealed(t *testing.T, s TOTPStore) {
	t.Helper()
	newPerson(t, s, personOne)
	sealed := []byte{9, 8, 7, 6}
	e := serverSuccessEntry("totp:enroll-sealed", totpAt(entrySecond))
	enrollErr := s.EnrollTOTP(
		t.Context(),
		newPending(personOne, factorOne, sealed),
		e,
		serverEntry(e.Object, e.At),
	)
	if enrollErr != nil {
		t.Fatalf("enroll: %v", enrollErr)
	}
	countAbout(t, s, e.Object, 1)
	if _, err := s.TOTP(t.Context(), personOne); err == nil {
		t.Fatal("a pending factor is active, want ErrNotFound")
	}
	// The store must keep its own copy of the bytes.
	sealed[0] = 0
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorOne},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		serverSuccessEntry("totp:confirm-sealed", totpAt(entrySecond)),
		serverEntry("totp:confirm-sealed-refusal", totpAt(entrySecond)),
	)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	got, err := s.TOTP(t.Context(), personOne)
	if err != nil {
		t.Fatalf("read the factor: %v", err)
	}
	if got.ID != factorOne || got.PersonID != personOne || got.Pending || !bytes.Equal(got.Sealed, []byte{9, 8, 7, 6}) {
		t.Fatalf("factor = %+v, want the enrolled values, active", got)
	}
	got.Sealed[1] = 0
	again, err := s.TOTP(t.Context(), personOne)
	if err != nil || !bytes.Equal(again.Sealed, []byte{9, 8, 7, 6}) {
		t.Fatalf("sealed bytes after a change of the returned copy = %v, %v; want them unchanged", again.Sealed, err)
	}
}

func testEnrollInvalid(t *testing.T, s TOTPStore) {
	t.Helper()
	newPerson(t, s, personOne)
	bad := make([]stepup.TOTP, 0, someAttempts)
	for range 5 {
		bad = append(bad, newPending(personOne, factorOne, []byte{1}))
	}
	bad[0].ID = ""
	bad[1].Sealed = nil
	bad[2].Pending = false
	bad[3].PendingUntil = time.Time{}
	bad[4].PersonID = ""
	withStep := newPending(personOne, factorOne, []byte{1})
	withStep.LastStep = 1
	withFailures := newPending(personOne, factorOne, []byte{1})
	withFailures.Failures = 1
	withLock := newPending(personOne, factorOne, []byte{1})
	withLock.LockedUntil = totpAt(confirmSecond)
	disabled := newPending(personOne, factorOne, []byte{1})
	disabled.Disabled = true
	tooLong := newPending(personOne, factorOne, make([]byte, sealedTooLong))
	bad = append(bad, withStep, withFailures, withLock, disabled, tooLong)
	for i := range bad {
		e := serverSuccessEntry("totp:enroll-invalid", totpAt(entrySecond))
		r := serverEntry("totp:enroll-invalid-refusal-"+strconv.Itoa(i), totpAt(entrySecond))
		err := s.EnrollTOTP(t.Context(), bad[i], e, r)
		wantErr(t, "enroll of an invalid factor", err, stepup.ErrInvalid)
		countAbout(t, s, r.Object, 1)
	}
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorOne},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		serverSuccessEntry("totp:confirm-none", totpAt(entrySecond)),
		serverEntry("totp:confirm-none-refusal", totpAt(entrySecond)),
	)
	wantErr(t, "confirm after invalid enrolls", err, stepup.ErrNotFound)
}

func testEnrollIDInUse(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	newPerson(t, s, personTwo)
	for _, p := range []string{personOne, personTwo} {
		r := f.entry("enroll")
		err := s.EnrollTOTP(
			t.Context(),
			newPending(p, factorOne, []byte{5}),
			f.successEntry("enroll"),
			r,
		)
		wantErr(t, "enroll with the ID of the active factor of "+p, err, stepup.ErrInvalid)
		countAbout(t, s, r.Object, 1)
	}
	if got := f.factorNow(); got.ID != factorOne || !bytes.Equal(got.Sealed, []byte{1, 2, 3}) {
		t.Fatalf("active factor after a refused enroll = %+v, want the first factor", got)
	}
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personTwo, ID: factorOne},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	wantErr(t, "confirm of a refused enroll", err, stepup.ErrNotFound)

	f.enroll(factorTwo, []byte{6})
	r := f.entry("enroll")
	err = s.EnrollTOTP(
		t.Context(),
		newPending(personTwo, factorTwo, []byte{7}),
		f.successEntry("enroll"),
		r,
	)
	wantErr(t, "enroll with the ID of a pending factor", err, stepup.ErrInvalid)
	countAbout(t, s, r.Object, 1)
	_, err = s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personTwo, ID: factorTwo},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	wantErr(t, "confirm of a refused enroll", err, stepup.ErrNotFound)
	f.confirm(factorTwo)
	if got := f.factorNow(); !bytes.Equal(got.Sealed, []byte{6}) {
		t.Fatalf("sealed bytes of the confirmed factor = %v, want the bytes of the first enroll", got.Sealed)
	}
}

func testPendingKeepsActive(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
	f.enroll("tot-3", []byte{3})
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorTwo},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	wantErr(t, "confirm of a pending factor that a new enroll replaced", err, stepup.ErrNotFound)
}

func testConfirmActivates(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	e := f.successEntry("confirm")
	_, confirmErr := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorTwo},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		e,
		f.entry("confirm-refusal"),
	)
	if confirmErr != nil {
		t.Fatalf("confirm: %v", confirmErr)
	}
	countAbout(t, s, e.Object, 1)
	if got := f.factorNow(); got.ID != factorTwo || got.Pending || !bytes.Equal(got.Sealed, []byte{2}) {
		t.Fatalf("active factor = %+v, want tot-2", got)
	}
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorTwo},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	wantErr(t, "second confirm", err, stepup.ErrNotFound)
}

func testConfirmExpired(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	e := f.entry("confirm")
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorTwo},
			Step:       confirmStep,
			At:         totpAt(pendingUntilSecond + 1),
			Generation: 0,
		},
		f.successEntry("confirm"),
		e,
	)
	wantErr(t, "confirm after the pending expiry", err, stepup.ErrExpired)
	countAbout(t, s, e.Object, 1)
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
	// The end of the wait is the last moment of a valid confirm.
	_, err = s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorTwo},
			Step:       confirmStep,
			At:         totpAt(pendingUntilSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	if err != nil {
		t.Fatalf("confirm at the end of the wait: %v", err)
	}
}

func testConfirmNoPending(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	newPerson(t, s, personTwo)
	for _, p := range []string{personOne, personTwo} {
		e := f.entry("confirm")
		_, err := s.ConfirmTOTP(
			t.Context(),
			stepup.TOTPConfirm{
				TOTPRef:    stepup.TOTPRef{PersonID: p, ID: factorNine},
				Step:       confirmStep,
				At:         totpAt(confirmSecond),
				Generation: 0,
			},
			f.successEntry("confirm"),
			e,
		)
		wantErr(t, "confirm with no pending factor", err, stepup.ErrNotFound)
		countAbout(t, s, e.Object, 1)
	}
	f.enroll(factorTwo, []byte{2})
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			TOTPRef:    stepup.TOTPRef{PersonID: personOne, ID: factorNine},
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	wantErr(t, "confirm with another ID", err, stepup.ErrNotFound)
}

// confirmed is the answer of a confirm, and the objects of its two entries.
type confirmed struct {
	generation uint64
	err        error
	success    string
	refusal    string
}

// confirmWith confirms the factor id of the person of f with the step and the
// expected generation.
func (f *totpFixture) confirmWith(id string, step int64, generation uint64) confirmed {
	f.t.Helper()
	e, refused := f.successEntry("confirm"), f.entry("confirm-refusal")
	g, err := f.s.ConfirmTOTP(
		f.t.Context(),
		stepup.TOTPConfirm{
			TOTPRef: stepup.TOTPRef{PersonID: f.person, ID: id}, Step: step, At: totpAt(confirmSecond),
			Generation: generation,
		},
		e, refused,
	)
	return confirmed{generation: g, err: err, success: e.Object, refusal: refused.Object}
}

func testConfirmBadStep(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	for _, step := range []int64{0, -1} {
		got := f.confirmWith(factorTwo, step, 0)
		wantErr(t, "confirm with no step", got.err, stepup.ErrInvalid)
		countAbout(t, s, got.success, 0)
		countAbout(t, s, got.refusal, 1)
	}
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
}

func testConfirmStepOnce(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	if got := f.confirmWith(factorTwo, firstStep, 0); got.err != nil {
		t.Fatalf("confirm: %v", got.err)
	}
	if got := f.factorNow(); got.LastStep != firstStep {
		t.Fatalf("last step = %d, want %d", got.LastStep, firstStep)
	}
	ref := stepup.TOTPRef{PersonID: personOne, ID: factorTwo}
	at := totpAt(startSecond)
	err := s.AcceptSignInStep(t.Context(), ref, firstStep, at, f.entry("replay"))
	wantErr(t, "the code of the confirm at a sign-in", err, stepup.ErrUsed)
	if err = s.AcceptSignInStep(t.Context(), ref, firstStep+1, at, f.entry("next")); err != nil {
		t.Fatalf("the next code at a sign-in: %v", err)
	}
}

func testConfirmBumps(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	// The fixture confirmed one factor, so the person has the generation 2.
	for want := uint64(3); want < 5; want++ {
		id := "tot-round-" + strconv.FormatUint(want, 10)
		f.enroll(id, []byte{2})
		if got := f.confirmWith(id, confirmStep, want-1); got.err != nil || got.generation != want {
			t.Fatalf("confirm = generation %d, %v; want %d", got.generation, got.err, want)
		}
		f.enroll(id+"-late", []byte{1})
		if got := f.confirmWith(id+"-late", confirmStep, want-1); !errors.Is(got.err, session.ErrGenerationChanged) {
			t.Fatalf("confirm of an ended sign-in: err = %v, want ErrGenerationChanged", got.err)
		}
	}
}

func testConfirmOtherGeneration(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	refused := f.confirmWith(factorTwo, confirmStep, 9)
	wantErr(t, "confirm with another generation", refused.err, session.ErrGenerationChanged)
	countAbout(t, s, refused.success, 0)
	countAbout(t, s, refused.refusal, 0)
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
	if again := f.confirmWith(factorTwo, confirmStep, 0); again.err != nil {
		t.Fatalf("confirm after the refusal: %v", again.err)
	}
}

func testPendingRead(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	wantErr(t, "pending factor after a confirm", errOf(s.PendingTOTP(t.Context(), personOne)), stepup.ErrNotFound)
	f.enroll(factorTwo, []byte{2})
	got, err := s.PendingTOTP(t.Context(), personOne)
	if err != nil || got.ID != factorTwo || got.PersonID != personOne || !got.Pending ||
		!got.PendingUntil.Equal(totpAt(pendingUntilSecond)) || !bytes.Equal(got.Sealed, []byte{2}) {
		t.Fatalf("pending factor = %+v, %v; want tot-2", got, err)
	}
	wantErr(t, "pending factor of another person", errOf(s.PendingTOTP(t.Context(), personTwo)), stepup.ErrNotFound)
}

func testNoActiveFactor(t *testing.T, s TOTPStore) {
	t.Helper()
	newPerson(t, s, personOne)
	wantErr(t, "factor of a person with no factor", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
	wantErr(t, "factor of a missing person", errOf(s.TOTP(t.Context(), "prn-none")), stepup.ErrNotFound)
	err := s.EnrollTOTP(
		t.Context(),
		newPending(personOne, factorOne, []byte{1}),
		serverSuccessEntry("totp:enroll-only", totpAt(entrySecond)),
		serverEntry("totp:enroll-only-refusal", totpAt(entrySecond)),
	)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	wantErr(t, "factor of a person with a pending factor", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
}

// errOf returns the error of a call that also returns a factor.
func errOf[T any](_ T, err error) error { return err }

func testAcceptedStepOnce(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustAccept(f.mustBegin(at), firstStep)
	f.refuseAccept(f.mustBegin(at), firstStep, at, stepup.ErrUsed)
	f.wantState(1, firstStep, stateActive)
}

func testBeginRecordsReservation(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	if len(a.ID) <= len("tra-") || a.ID[:4] != "tra-" {
		t.Fatalf("reservation ID = %q, want the prefix tra-", a.ID)
	}
	if a.PersonID != personOne || a.TOTPID != factorOne || a.Count != 1 || !a.At.Equal(at) ||
		!a.ExpiresAt.Equal(at.Add(stepup.ReservationTTL)) {
		t.Fatalf(
			"reservation = %+v, want person prn-p1, factor tot-1, count 1, at %s, expiry %s later",
			a,
			at,
			stepup.ReservationTTL,
		)
	}
	b := f.mustBegin(at)
	if b.ID == a.ID {
		t.Fatalf("two attempts have the reservation ID %q", a.ID)
	}
	f.mustAccept(a, firstStep)
}

func testAcceptFabricated(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	live := f.mustBegin(at)
	copies := make([]stepup.Attempt, 0, copyCount)
	for range copyCount {
		copies = append(copies, live)
	}
	copies[0].ID = "tra-fabricated"
	copies[1].PersonID = "prn-other"
	copies[2].TOTPID = factorOther
	copies[3].Count++
	copies[4].At = copies[4].At.Add(1)
	copies[5].ExpiresAt = copies[5].ExpiresAt.Add(1)
	copies[6] = stepup.Attempt{
		ID:        "tra-none",
		PersonID:  personOne,
		TOTPID:    factorOne,
		Count:     1,
		At:        at,
		ExpiresAt: at.Add(stepup.ReservationTTL),
	}
	for i := range copies {
		f.refuseAccept(copies[i], firstStep, at, stepup.ErrNotFound)
	}
	f.wantState(1, confirmStep, stateActive)
	f.mustAccept(live, firstStep)
}

func testAcceptConsumed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	a := f.mustBegin(totpAt(startSecond))
	f.mustAccept(a, firstStep)
	f.refuseAccept(a, firstStep+1, a.At, stepup.ErrUsed)
	f.wantState(0, firstStep, stateActive)
}

func testAcceptExpired(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	f.mustAccept(f.mustBegin(at), firstStep)
	b := f.mustBegin(at)
	f.refuseAccept(b, firstStep+1, b.ExpiresAt, stepup.ErrExpired)
	f.refuseAccept(b, firstStep+1, b.ExpiresAt.Add(stepup.ReservationTTL), stepup.ErrExpired)
	f.wantState(1, firstStep, stateActive)
	// The expired reservation was not consumed.
	f.mustAccept(b, firstStep+1)
	// A reservation is valid up to its expiry.
	if _, err := f.accept(a, firstStep+twice, a.ExpiresAt.Add(-1)); err != nil {
		t.Fatalf("accept just before the expiry: %v", err)
	}
}

func testAcceptNotHigher(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustAccept(f.mustBegin(at), firstStep)
	a := f.mustBegin(at)
	f.refuseAccept(a, firstStep, at, stepup.ErrUsed)
	f.wantState(1, firstStep, stateActive)
	f.refuseAccept(a, firstStep+1, at, stepup.ErrUsed)
	f.wantState(1, firstStep, stateActive)
}

func testPassAfterOwnLock(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	list, _ := f.drive(stepup.TOTPLockLimit, at)
	f.wantState(stepup.TOTPLockLimit, confirmStep, stateLocked)
	f.mustAccept(list[len(list)-1], firstStep)
	f.wantState(0, firstStep, stateActive)
}

func testPassAfterConcurrentLock(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	list, _ := f.drive(stepup.TOTPLockLimit, at)
	f.wantState(stepup.TOTPLockLimit, confirmStep, stateLocked)
	// The ninth attempt came before the attempt that set the lock.
	f.mustAccept(list[smallBatch-1], firstStep)
	f.wantState(0, firstStep, stateActive)
}

func testDisabledStale(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	stale := list[stepup.TOTPDisableLimit-6]
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
	for range 2 {
		f.refuseAccept(stale, firstStep, stale.At, stepup.ErrDisabled)
	}
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
}

func testDisabledConsumed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	consumed := f.mustBegin(at)
	f.mustAccept(consumed, firstStep)
	f.drive(stepup.TOTPDisableLimit, at)
	f.wantState(stepup.TOTPDisableLimit, firstStep, stateDisabled)
	for range 2 {
		f.refuseAccept(consumed, firstStep+1, consumed.At, stepup.ErrDisabled)
	}
	f.wantState(stepup.TOTPDisableLimit, firstStep, stateDisabled)
}

func testDisabledExpired(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
	expired := list[0]
	for range 2 {
		f.refuseAccept(expired, firstStep, expired.ExpiresAt.Add(stepup.ReservationTTL), stepup.ErrDisabled)
	}
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
}

func testDisabledReplayedStep(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustAccept(f.mustBegin(at), firstStep)
	list, _ := f.drive(stepup.TOTPDisableLimit, at)
	replayed := list[0]
	f.wantState(stepup.TOTPDisableLimit, firstStep, stateDisabled)
	for range 2 {
		f.refuseAccept(replayed, firstStep, replayed.At, stepup.ErrDisabled)
	}
	f.wantState(stepup.TOTPDisableLimit, firstStep, stateDisabled)
}

func testResetEndsReservations(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	resetErr := s.ResetTOTP(
		t.Context(),
		personOne,
		f.successEntry("reset"),
		f.entry("reset-refusal"),
	)
	if resetErr != nil {
		t.Fatalf("reset: %v", resetErr)
	}
	f.refuseAccept(a, firstStep, at, stepup.ErrNotFound)

	g := newFixture(t, s, personTwo, factorTwo)
	b := g.mustBegin(at)
	g.enroll("tot-3", []byte{3})
	g.confirm("tot-3")
	g.refuseAccept(b, firstStep, at, stepup.ErrNotFound)
	g.wantState(0, confirmStep, stateActive)
}

func testEarlierStep(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustAccept(f.mustBegin(at), firstStep)
	f.refuseAccept(f.mustBegin(at), firstStep-1, at, stepup.ErrUsed)
	f.wantState(1, firstStep, stateActive)
}

func testTwoAcceptsOneStep(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	list := make([]stepup.Attempt, 0, racers)
	for range racers {
		list = append(list, f.mustBegin(at))
	}
	errs := atOnce(racers, func(i int) error {
		_, err := f.accept(list[i], firstStep, at)
		return err
	})
	got := tally(errs, stepup.ErrUsed)
	if got.passed != 1 || got.refused != racers-1 || got.other != 0 {
		t.Fatalf(
			"accepts at the same time = %d passed, %d ErrUsed, %d other; want 1, %d, 0",
			got.passed,
			got.refused,
			got.other,
			racers-1,
		)
	}
	if got := f.factorNow(); got.LastStep != firstStep {
		t.Fatalf("last step = %d, want %d", got.LastStep, firstStep)
	}
}
