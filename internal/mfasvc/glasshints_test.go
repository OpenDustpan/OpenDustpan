package mfasvc_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestNewBreakGlassPasskeyIsKnownAtOnce adds a break-glass account, adds a passkey
// to one and rotates a passkey. The service knows each new passkey with no load. It
// does not learn the passkey of another person, and no refused one.
func TestNewBreakGlassPasskeyIsKnownAtOnce(t *testing.T) {
	t.Parallel()

	f := newBreakGlassFixture(t)
	known := func(what string, id []byte, want bool) {
		t.Helper()

		if got := f.svc.KnowsGlassPasskey(id); got != want {
			t.Errorf("%s: known = %t, want %t", what, got, want)
		}
	}

	registered, key := f.register(t, glass, "first")
	known("passkey of the register ceremony", registered.ID, true)

	person, _ := f.register(t, alice, "laptop")
	known("passkey of a person with no break-glass account", person.ID, false)

	next := newPasskey("next")
	if err := f.svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), glass, key.ID, next); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	known("passkey of the rotation", next.CredentialID, true)

	refused := newPasskey("refused")
	if err := f.svc.RotatePasskey(t.Context(), adminActor(glass, "ses-glass"), glass, "pky-none", refused); err == nil {
		t.Fatal("the rotation of an unknown passkey passed")
	}

	known("passkey of a refused rotation", refused.CredentialID, false)

	var first mfa.Passkey

	first.Name, first.CredentialID, first.PublicKey = "first", []byte("credential-added"), mfatest.ValidPublicKey()

	_, _, err := f.svc.AddBreakGlassPerson(
		t.Context(), adminActor(glass, "ses-glass"), newPersonInput("break-glass:new"), first,
	)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	known("passkey of a new account", first.CredentialID, true)

	// Another process learns the same passkeys from the store.
	other := serviceOverStore(t, f, f.store)
	if err := other.LearnGlassPasskeys(t.Context()); err != nil {
		t.Fatalf("load: %v", err)
	}

	for _, tc := range []struct {
		name string
		id   []byte
		want bool
	}{
		{name: "rotated", id: next.CredentialID, want: true},
		{name: "added", id: first.CredentialID, want: true},
		{name: "old", id: registered.ID, want: false},
		{name: "of another person", id: person.ID, want: false},
	} {
		if got := other.KnowsGlassPasskey(tc.id); got != tc.want {
			t.Errorf("after the load: %s passkey known = %t, want %t", tc.name, got, tc.want)
		}
	}
}
