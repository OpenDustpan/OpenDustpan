package stepuptest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// EnrollmentStore is a store that also keeps the enrollment codes and the
// session generations. A TOTP factor and each of them end each other.
type EnrollmentStore interface {
	TOTPStore
	mfa.EnrollmentCodeStore
	session.PrincipalStateStore
	DisablePrincipal(ctx context.Context, id string, e audit.Entry) error
}

// RunTOTPEnrollment runs the cases of a store that keeps the TOTP factors
// together with the enrollment codes and the session generations.
func RunTOTPEnrollment(t *testing.T, newStore func(t *testing.T) EnrollmentStore) {
	t.Helper()
	for name, test := range map[string]func(t *testing.T, s EnrollmentStore){
		"an enroll of a break-glass account or a disabled person fails with ErrInvalid": testEnrollNotEnrollable,
		"a confirm of a person disabled after the enroll fails with ErrInvalid":         testConfirmNotEnrollable,
		"a confirm deletes the open enrollment code with an entry":                      testConfirmEndsCode,
		"a refused confirm keeps the open enrollment code":                              testRefusedConfirmKeepsCode,
		"a new session generation deletes the pending factor only":                      testBumpEndsPending,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, newStore(t))
		})
	}
}

func testEnrollNotEnrollable(t *testing.T, s EnrollmentStore) {
	t.Helper()
	glass := totpPrincipalOf("prn-glass", "glass", principal.KindPerson)
	glass.BreakGlass = true
	mustTOTPPrincipal(t, s, glass)
	mustTOTPPrincipal(t, s, totpPrincipalOf("prn-demo", principal.DemoSubject, principal.KindPerson))
	newPerson(t, s, "prn-off")
	if err := s.DisablePrincipal(t.Context(), "prn-off", serverSuccessEntry("off", totpAt(0))); err != nil {
		t.Fatalf("disable: %v", err)
	}
	for _, id := range []string{"prn-glass", "prn-demo", "prn-off"} {
		object := "totp:not-enrollable-" + id
		err := s.EnrollTOTP(t.Context(), newPending(id, "tot-"+id, []byte{1}),
			serverSuccessEntry(object, totpAt(entrySecond)), serverEntry(object, totpAt(entrySecond)))
		wantErr(t, "enroll of "+id, err, stepup.ErrInvalid)
		if got := wantTOTPEntries(t, s, object, 1); got[0].Outcome != audit.OutcomeDenied {
			t.Fatalf("entry outcome = %s, want denied", got[0].Outcome)
		}
		wantErr(t, "pending factor of "+id, errOf(s.PendingTOTP(t.Context(), id)), stepup.ErrNotFound)
	}
}

// testConfirmNotEnrollable proves the check of the confirm alone: the enroll
// passed before the change of the person.
func testConfirmNotEnrollable(t *testing.T, s EnrollmentStore) {
	t.Helper()
	newPerson(t, s, personOne)
	if err := s.EnrollTOTP(t.Context(), newPending(personOne, factorOne, []byte{1}),
		serverSuccessEntry("totp:late-enroll", totpAt(entrySecond)),
		serverEntry("totp:late-enroll-refusal", totpAt(entrySecond))); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if err := s.DisablePrincipal(t.Context(), personOne, serverSuccessEntry("off", totpAt(0))); err != nil {
		t.Fatalf("disable: %v", err)
	}
	_, err := s.ConfirmTOTP(t.Context(), stepup.TOTPConfirm{
		TOTPRef: stepup.TOTPRef{PersonID: personOne, ID: factorOne},
		Step:    confirmStep, At: totpAt(confirmSecond), Generation: 0,
	}, serverSuccessEntry("totp:late-confirm", totpAt(confirmSecond)),
		serverEntry("totp:late-confirm-refusal", totpAt(confirmSecond)))
	wantErr(t, "confirm of a disabled person", err, stepup.ErrInvalid)
	if got := wantTOTPEntries(t, s, "totp:late-confirm-refusal", 1); got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entry outcome = %s, want denied", got[0].Outcome)
	}
	wantErr(t, "active factor", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
}

// openCode stores an open enrollment code for personOne.
func openCode(t *testing.T, s EnrollmentStore) {
	t.Helper()
	var c mfa.EnrollmentCode
	c.ID, c.PersonID, c.CreatedBy, c.Reason = "enc-1", personOne, "prn-admin", "new laptop"
	c.CreatedAt = totpAt(0)
	c.ExpiresAt = c.CreatedAt.Add(time.Hour)
	err := s.IssueEnrollmentCode(t.Context(), c, mfa.DigestOf([]byte("code")),
		func(mfa.EnrollmentCode) audit.Entry { return serverSuccessEntry("code-old", totpAt(0)) },
		serverSuccessEntry("code", totpAt(0)), serverEntry("code-refusal", totpAt(0)))
	if err != nil {
		t.Fatalf("issue the enrollment code: %v", err)
	}
}

func testConfirmEndsCode(t *testing.T, s EnrollmentStore) {
	t.Helper()
	newPerson(t, s, "prn-admin")
	f := newFixture(t, s, personOne, factorOne)
	openCode(t, s)
	f.enroll(factorTwo, []byte{2})
	if _, err := s.EnrollmentCodeOf(t.Context(), personOne); err != nil {
		t.Fatalf("code after an enroll: %v", err)
	}
	got := f.confirmWith(factorTwo, confirmStep, 0)
	if got.err != nil {
		t.Fatalf("confirm: %v", got.err)
	}
	wantErr(t, "code after the confirm", errOf(s.EnrollmentCodeOf(t.Context(), personOne)), mfa.ErrNotFound)
	// The entry of the code comes with the entry of the confirm.
	entries := wantTOTPEntries(t, s, got.success, 2)
	n := 0
	for i := range entries {
		if entries[i].Action == stepup.ActionEnrollmentCodeRevoked && slices.ContainsFunc(entries[i].Changes,
			func(c audit.Change) bool { return c.New == "enc-1" }) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("entries of the ended code = %d, want 1", n)
	}
}

func testRefusedConfirmKeepsCode(t *testing.T, s EnrollmentStore) {
	t.Helper()
	newPerson(t, s, "prn-admin")
	f := newFixture(t, s, personOne, factorOne)
	openCode(t, s)
	f.enroll(factorTwo, []byte{2})
	for _, got := range []confirmed{f.confirmWith(factorTwo, 0, 0), f.confirmWith(factorTwo, confirmStep, 9)} {
		if got.err == nil {
			t.Fatal("confirm passed, want a refusal")
		}
	}
	if _, err := s.EnrollmentCodeOf(t.Context(), personOne); err != nil {
		t.Fatalf("code after a refused confirm: %v", err)
	}
}

func testBumpEndsPending(t *testing.T, s EnrollmentStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	_, err := s.BumpGeneration(t.Context(), personOne, session.BumpPassword, 9, serverSuccessEntry("bump", totpAt(0)))
	wantErr(t, "bump of another generation", err, session.ErrGenerationChanged)
	if _, err = s.PendingTOTP(t.Context(), personOne); err != nil {
		t.Fatalf("pending factor after a refused bump: %v", err)
	}
	_, err = s.BumpGeneration(t.Context(), personOne, session.BumpPassword, 0, serverSuccessEntry("bump", totpAt(0)))
	if err != nil {
		t.Fatalf("bump: %v", err)
	}
	if err = errOf(s.PendingTOTP(t.Context(), personOne)); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("pending factor after a bump: %v, want ErrNotFound", err)
	}
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor after a bump = %s, want %s", got.ID, factorOne)
	}
}
