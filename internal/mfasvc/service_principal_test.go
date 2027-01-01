package mfasvc_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// carol is a person of an identity provider.
const carol = "prn-carol"

// addCarol stores carol, and a rule for the usernames that start with "svc-".
func addCarol(t *testing.T, f *fixture) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: clockStart(), UpdatedAt: clockStart(), DisabledAt: time.Time{}, ID: carol, Subject: "corp:carol",
		DisplayName: "Carol", Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	_, err := f.store.CreateOnSignIn(t.Context(), p, attemptAs("carol"), serviceclass.DecideSignIn,
		base(clockStart(), principal.Ref(carol)))
	if err != nil {
		t.Fatalf("first sign-in: %v", err)
	}

	glob, err := serviceclass.NewGlob("svc-*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	rule, err := serviceclass.CreateRule(serviceclass.RuleWrite{
		At: clockStart(), Glob: glob, OwnerID: "", Existing: serviceclass.ExistingSkip,
	}, "admin")
	if err != nil {
		t.Fatalf("rule: %v", err)
	}

	e := base(clockStart(), serviceclass.RuleRef(rule.ID()))
	if _, err := f.store.CreateClassificationRule(t.Context(), rule, e); err != nil {
		t.Fatalf("store the rule: %v", err)
	}
}

func attemptAs(username string) serviceclass.Attempt {
	return serviceclass.Attempt{At: clockStart(), By: "test", Username: username}
}

// TestServicePrincipalGetsNoPasskey classifies a person between the start and
// the end of the registration of a passkey. The server stores no passkey, and
// the refusal has a denied entry.
func TestServicePrincipalGetsNoPasskey(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	addCarol(t, f)

	a := actor(carol, "ses-carol")

	options, err := f.svc.BeginRegistration(t.Context(), a, personOf(carol))
	if err != nil {
		t.Fatalf("begin the registration of a person: %v", err)
	}

	r, err := f.store.ClassifyOnSignIn(t.Context(), "corp:carol", attemptAs("svc-carol"), serviceclass.DecideSignIn,
		base(clockStart(), principal.Ref(carol)))
	if err != nil || r.Decision.Outcome() != serviceclass.OutcomeClassified {
		t.Fatalf("classification = %+v, %v", r.Decision, err)
	}

	c, err := webauthntest.ChallengeOf(options)
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	cred, err := webauthntest.NewCredential([]byte(carol), true)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	response, err := f.auth.Register(cred, webauthntest.For(c))
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	_, _, err = f.svc.FinishRegistration(
		t.Context(), a, personOf(carol), mfasvc.NewPasskey{Name: "key", Response: response, EnrollmentCode: ""},
	)
	f.wantRefusal(t, "passkey of a service principal", err, mfa.ErrInvalid, mfasvc.ActionAddRefused)

	keys, err := f.store.Passkeys(t.Context(), carol)
	if err != nil || len(keys) != 0 {
		t.Errorf("passkeys = %d, %v; want none", len(keys), err)
	}
}
