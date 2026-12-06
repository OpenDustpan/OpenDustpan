package stepuptest

import (
	"bytes"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/principal"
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
	e := serverEntry("totp:enroll-sealed", totpAt(entrySecond))
	if err := s.EnrollTOTP(t.Context(), newPending(personOne, factorOne, sealed), e); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	countAbout(t, s, e.Object, 1)
	if _, err := s.TOTP(t.Context(), personOne); err == nil {
		t.Fatal("a pending factor is active, want ErrNotFound")
	}
	// The store must keep its own copy of the bytes.
	sealed[0] = 0
	err := s.ConfirmTOTP(
		t.Context(),
		personOne,
		factorOne,
		totpAt(confirmSecond),
		serverEntry("totp:confirm-sealed", totpAt(entrySecond)),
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
	for i := range bad {
		err := s.EnrollTOTP(t.Context(), bad[i], serverEntry("totp:enroll-invalid", totpAt(entrySecond)))
		wantErr(t, "enroll of an invalid factor", err, stepup.ErrInvalid)
	}
	err := s.ConfirmTOTP(
		t.Context(),
		personOne,
		factorOne,
		totpAt(confirmSecond),
		serverEntry("totp:confirm-none", totpAt(entrySecond)),
	)
	wantErr(t, "confirm after invalid enrolls", err, stepup.ErrNotFound)
}

func testEnrollIDInUse(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	newPerson(t, s, personTwo)
	for _, p := range []string{personOne, personTwo} {
		err := s.EnrollTOTP(t.Context(), newPending(p, factorOne, []byte{5}), f.entry("enroll"))
		wantErr(t, "enroll with the ID of the active factor of "+p, err, stepup.ErrInvalid)
	}
	if got := f.factorNow(); got.ID != factorOne || !bytes.Equal(got.Sealed, []byte{1, 2, 3}) {
		t.Fatalf("active factor after a refused enroll = %+v, want the first factor", got)
	}
	err := s.ConfirmTOTP(t.Context(), personTwo, factorOne, totpAt(confirmSecond), f.entry("confirm"))
	wantErr(t, "confirm of a refused enroll", err, stepup.ErrNotFound)

	f.enroll("tot-2", []byte{6})
	err = s.EnrollTOTP(t.Context(), newPending(personTwo, "tot-2", []byte{7}), f.entry("enroll"))
	wantErr(t, "enroll with the ID of a pending factor", err, stepup.ErrInvalid)
	err = s.ConfirmTOTP(t.Context(), personTwo, "tot-2", totpAt(confirmSecond), f.entry("confirm"))
	wantErr(t, "confirm of a refused enroll", err, stepup.ErrNotFound)
	f.confirm("tot-2")
	if got := f.factorNow(); !bytes.Equal(got.Sealed, []byte{6}) {
		t.Fatalf("sealed bytes of the confirmed factor = %v, want the bytes of the first enroll", got.Sealed)
	}
}

func testPendingKeepsActive(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll("tot-2", []byte{2})
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
	f.enroll("tot-3", []byte{3})
	err := s.ConfirmTOTP(t.Context(), personOne, "tot-2", totpAt(confirmSecond), f.entry("confirm"))
	wantErr(t, "confirm of a pending factor that a new enroll replaced", err, stepup.ErrNotFound)
}

func testConfirmActivates(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll("tot-2", []byte{2})
	e := f.entry("confirm")
	if err := s.ConfirmTOTP(t.Context(), personOne, "tot-2", totpAt(confirmSecond), e); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	countAbout(t, s, e.Object, 1)
	if got := f.factorNow(); got.ID != "tot-2" || got.Pending || !bytes.Equal(got.Sealed, []byte{2}) {
		t.Fatalf("active factor = %+v, want tot-2", got)
	}
	err := s.ConfirmTOTP(t.Context(), personOne, "tot-2", totpAt(confirmSecond), f.entry("confirm"))
	wantErr(t, "second confirm", err, stepup.ErrNotFound)
}

func testConfirmExpired(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll("tot-2", []byte{2})
	e := f.entry("confirm")
	err := s.ConfirmTOTP(t.Context(), personOne, "tot-2", totpAt(pendingUntilSecond+1), e)
	wantErr(t, "confirm after the pending expiry", err, stepup.ErrExpired)
	countAbout(t, s, e.Object, 1)
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
	// The end of the wait is the last moment of a valid confirm.
	err = s.ConfirmTOTP(
		t.Context(),
		personOne,
		"tot-2",
		totpAt(pendingUntilSecond),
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
		err := s.ConfirmTOTP(t.Context(), p, "tot-9", totpAt(confirmSecond), e)
		wantErr(t, "confirm with no pending factor", err, stepup.ErrNotFound)
		countAbout(t, s, e.Object, 1)
	}
	f.enroll("tot-2", []byte{2})
	err := s.ConfirmTOTP(t.Context(), personOne, "tot-9", totpAt(confirmSecond), f.entry("confirm"))
	wantErr(t, "confirm with another ID", err, stepup.ErrNotFound)
}

func testNoActiveFactor(t *testing.T, s TOTPStore) {
	t.Helper()
	newPerson(t, s, personOne)
	wantErr(t, "factor of a person with no factor", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
	wantErr(t, "factor of a missing person", errOf(s.TOTP(t.Context(), "prn-none")), stepup.ErrNotFound)
	err := s.EnrollTOTP(
		t.Context(),
		newPending(personOne, factorOne, []byte{1}),
		serverEntry("totp:enroll-only", totpAt(entrySecond)),
	)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	wantErr(t, "factor of a person with a pending factor", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
}

// errOf returns the error of a call that also returns a factor.
func errOf(_ stepup.TOTP, err error) error { return err }

func testAcceptedStepOnce(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustAccept(f.mustBegin(at), firstStep)
	f.refuseAccept(f.mustBegin(at), firstStep, at, stepup.ErrUsed)
	f.wantState(totpState{failures: 1, lastStep: firstStep, locked: false, disabled: false})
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
	f.wantState(totpState{failures: 1, lastStep: 0, locked: false, disabled: false})
	f.mustAccept(live, firstStep)
}

func testAcceptConsumed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	a := f.mustBegin(totpAt(startSecond))
	f.mustAccept(a, firstStep)
	f.refuseAccept(a, firstStep+1, a.At, stepup.ErrUsed)
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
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
	f.wantState(totpState{failures: 1, lastStep: firstStep, locked: false, disabled: false})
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
	f.wantState(totpState{failures: 1, lastStep: firstStep, locked: false, disabled: false})
	f.refuseAccept(a, firstStep+1, at, stepup.ErrUsed)
	f.wantState(totpState{failures: 1, lastStep: firstStep, locked: false, disabled: false})
}

func testPassAfterOwnLock(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	list, _ := f.drive(stepup.TOTPLockLimit, at)
	f.wantState(totpState{failures: stepup.TOTPLockLimit, lastStep: 0, locked: true, disabled: false})
	f.mustAccept(list[len(list)-1], firstStep)
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
}

func testPassAfterConcurrentLock(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	list, _ := f.drive(stepup.TOTPLockLimit, at)
	f.wantState(totpState{failures: stepup.TOTPLockLimit, lastStep: 0, locked: true, disabled: false})
	// The ninth attempt came before the attempt that set the lock.
	f.mustAccept(list[smallBatch-1], firstStep)
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
}

func testDisabledStale(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	stale := list[stepup.TOTPDisableLimit-6]
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
	for range 2 {
		f.refuseAccept(stale, firstStep, stale.At, stepup.ErrDisabled)
	}
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
}

func testResetEndsReservations(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	if err := s.ResetTOTP(t.Context(), personOne, f.entry("reset")); err != nil {
		t.Fatalf("reset: %v", err)
	}
	f.refuseAccept(a, firstStep, at, stepup.ErrNotFound)

	g := newFixture(t, s, personTwo, "tot-2")
	b := g.mustBegin(at)
	g.enroll("tot-3", []byte{3})
	g.confirm("tot-3")
	g.refuseAccept(b, firstStep, at, stepup.ErrNotFound)
	g.wantState(totpState{failures: 0, lastStep: 0, locked: false, disabled: false})
}

func testEarlierStep(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustAccept(f.mustBegin(at), firstStep)
	f.refuseAccept(f.mustBegin(at), firstStep-1, at, stepup.ErrUsed)
	f.wantState(totpState{failures: 1, lastStep: firstStep, locked: false, disabled: false})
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
	if c := tally(errs, stepup.ErrUsed); c.passed != 1 || c.refused != racers-1 || c.other != 0 {
		t.Fatalf(
			"accepts at the same time = %d passed, %d ErrUsed, %d other; want 1, %d, 0",
			c.passed,
			c.refused,
			c.other,
			racers-1,
		)
	}
	if got := f.factorNow(); got.LastStep != firstStep {
		t.Fatalf("last step = %d, want %d", got.LastStep, firstStep)
	}
}
