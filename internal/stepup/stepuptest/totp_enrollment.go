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
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// EnrollmentStore is a store that also keeps the enrollment codes and the
// session generations. A TOTP factor and each of them end each other.
type EnrollmentStore interface {
	TOTPStore
	mfa.EnrollmentCodeStore
	session.PrincipalStateStore
	AddPasskey(ctx context.Context, p mfa.Passkey, generation uint64, e audit.Entry) (uint64, error)
	RemovePasskey(ctx context.Context, personID, id string, generation uint64, e audit.Entry) (uint64, error)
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
		"an add of a passkey deletes the open enrollment code and the pending factor":   testPasskeyEndsCode,
		"a remove of a factor deletes the open enrollment code":                         testRemoveEndsCode,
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
	enrollErr := s.EnrollTOTP(t.Context(), newPending(personOne, factorOne, []byte{1}),
		serverSuccessEntry("totp:late-enroll", totpAt(entrySecond)),
		serverEntry("totp:late-enroll-refusal", totpAt(entrySecond)))
	if enrollErr != nil {
		t.Fatalf("enroll: %v", enrollErr)
	}
	if err := s.DisablePrincipal(t.Context(), personOne, serverSuccessEntry("off", totpAt(0))); err != nil {
		t.Fatalf("disable: %v", err)
	}
	_, err := s.ConfirmTOTP(t.Context(), stepup.TOTPConfirm{
		PersonID: personOne, ID: factorOne,
		Step: confirmStep, At: totpAt(confirmSecond), Generation: 0,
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
		&mfa.EnrollmentEntries{
			Success: serverSuccessEntry("code", totpAt(0)),
			Denial:  serverEntry("code-refusal", totpAt(0)),
		})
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
	wantCodeEnded(t, s, got.success, "the person added a factor")
}

// wantCodeEnded fails unless one of the two entries about object is the end of
// the code enc-1.
func wantCodeEnded(t *testing.T, s EnrollmentStore, object, cause string) {
	t.Helper()
	entries := wantTOTPEntries(t, s, object, twoEntries)
	n := 0
	for i := range entries {
		if entries[i].Action != stepup.ActionEnrollmentCodeRevoked {
			continue
		}
		changes := entries[i].Changes
		if !slices.ContainsFunc(changes, func(c audit.Change) bool { return c.Key == "cause" && c.New == cause }) {
			t.Errorf("the end of the code does not name the change %q", cause)
		}
		if slices.ContainsFunc(
			changes,
			func(c audit.Change) bool { return c.Key == "enrollmentCode" && c.New == "enc-1" },
		) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("entries of the ended code = %d, want 1", n)
	}
}

func testPasskeyEndsCode(t *testing.T, s EnrollmentStore) {
	t.Helper()
	newPerson(t, s, "prn-admin")
	f := newFixture(t, s, personOne, factorOne)
	openCode(t, s)
	f.enroll(factorTwo, []byte{2})
	var key mfa.Passkey
	key.ID, key.PersonID, key.Name, key.CreatedAt = "pky-1", personOne, "laptop", totpAt(0)
	key.CredentialID, key.PublicKey = []byte("credential-1"), mfatest.ValidPublicKey()
	const object = "passkey:pky-1"
	_, err := s.AddPasskey(t.Context(), key, otherGeneration, serverSuccessEntry(object, totpAt(entrySecond)))
	wantErr(t, "add with another generation", err, session.ErrGenerationChanged)
	if _, err = s.EnrollmentCodeOf(t.Context(), personOne); err != nil {
		t.Fatalf("code after a refused add: %v", err)
	}
	if _, err = s.AddPasskey(t.Context(), key, 0, serverSuccessEntry(object, totpAt(entrySecond))); err != nil {
		t.Fatalf("add: %v", err)
	}
	wantErr(t, "code after the add", errOf(s.EnrollmentCodeOf(t.Context(), personOne)), mfa.ErrNotFound)
	wantErr(t, "pending factor after the add", errOf(s.PendingTOTP(t.Context(), personOne)), stepup.ErrNotFound)
	wantCodeEnded(t, s, object, "the person added a factor")
}

// testRemoveEndsCode proves that a code from before the removal of a factor is
// no proof after it. A removal of nothing keeps the code.
func testRemoveEndsCode(t *testing.T, s EnrollmentStore) {
	t.Helper()
	newPerson(t, s, "prn-admin")
	newFixture(t, s, personOne, factorOne)
	var key mfa.Passkey
	key.ID, key.PersonID, key.Name, key.CreatedAt = "pky-1", personOne, "laptop", totpAt(0)
	key.CredentialID, key.PublicKey = []byte("credential-1"), mfatest.ValidPublicKey()
	if _, err := s.AddPasskey(t.Context(), key, 0, serverSuccessEntry("passkey:add", totpAt(0))); err != nil {
		t.Fatalf("add: %v", err)
	}
	openCode(t, s)
	_, err := s.RemovePasskey(t.Context(), personOne, "pky-9", 0, serverSuccessEntry("passkey:none", totpAt(0)))
	wantErr(t, "remove of an unknown passkey", err, mfa.ErrNotFound)
	if _, err = s.EnrollmentCodeOf(t.Context(), personOne); err != nil {
		t.Fatalf("code after a refused remove: %v", err)
	}
	const passkey, factor = "passkey:gone", "totp:gone"
	at := totpAt(entrySecond)
	if _, err = s.RemovePasskey(t.Context(), personOne, "pky-1", 0, serverSuccessEntry(passkey, at)); err != nil {
		t.Fatalf("remove the passkey: %v", err)
	}
	wantErr(t, "code after the passkey", errOf(s.EnrollmentCodeOf(t.Context(), personOne)), mfa.ErrNotFound)
	wantCodeEnded(t, s, passkey, "the person removed a factor")
	openCode(t, s)
	_, err = s.RemoveTOTP(t.Context(), stepup.TOTPRemoval{PersonID: personOne, ID: factorOne, Generation: 0},
		serverSuccessEntry(factor, at), serverEntry(factor, at))
	if err != nil {
		t.Fatalf("remove the TOTP factor: %v", err)
	}
	wantErr(t, "code after the TOTP factor", errOf(s.EnrollmentCodeOf(t.Context(), personOne)), mfa.ErrNotFound)
	wantCodeEnded(t, s, factor, "the person removed a factor")
}

func testRefusedConfirmKeepsCode(t *testing.T, s EnrollmentStore) {
	t.Helper()
	newPerson(t, s, "prn-admin")
	f := newFixture(t, s, personOne, factorOne)
	openCode(t, s)
	f.enroll(factorTwo, []byte{2})
	for _, got := range []confirmed{f.confirmWith(factorTwo, 0, 0), f.confirmWith(factorTwo, confirmStep, otherGeneration)} {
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
	_, err := s.BumpGeneration(
		t.Context(),
		personOne,
		session.BumpPassword,
		otherGeneration,
		serverSuccessEntry("bump", totpAt(0)),
	)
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
