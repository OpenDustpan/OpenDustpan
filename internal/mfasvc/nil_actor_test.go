package mfasvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/principal"
)

// entryCount returns the number of entries of @server, of every action.
func (f *fixture) entryCount(t *testing.T) int {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	return len(listing.Entries)
}

// nilActorEntries returns the entries of the action that the server wrote for
// a refusal with no actor.
func (f *fixture) nilActorEntries(t *testing.T, action string) []audit.Entry {
	t.Helper()

	all := f.entries(t, action)
	out := []audit.Entry{}

	for i := range all {
		e := &all[i]
		if e.Subject == history.ServerSubject && len(e.Changes) == 1 && e.Changes[0].Key == "cause" &&
			e.Changes[0].New == "no actor" {
			out = append(out, *e)
		}
	}

	return out
}

// TestNilActorIsRefused proves that each entry point of the service refuses a
// call with a nil Actor with ErrMissingActor, and writes one denial entry of
// the refused action on a server-side base. The HTTP adapter always passes an
// Actor, so this check is a defense-in-depth layer: a new caller that passes
// nil must still stop before any store write, and the refusal is recorded.
func TestNilActorIsRefused(t *testing.T) {
	t.Parallel()

	// The zero values are enough: the Actor check runs before any field is read.
	var (
		person  mfa.Person
		binding mfasvc.Binding
	)

	calls := []struct {
		name   string
		action string
		call   func(f *fixture) error
	}{
		{name: "BeginRegistration", action: mfasvc.ActionAddRefused, call: func(f *fixture) error {
			_, err := f.svc.BeginRegistration(t.Context(), nil, person)
			return err
		}},
		{name: "FinishRegistration", action: mfasvc.ActionAddRefused, call: func(f *fixture) error {
			_, err := f.svc.FinishRegistration(t.Context(), nil, person, "", nil)
			return err
		}},
		{name: "BeginAssertion", action: mfasvc.ActionCeremonyRefused, call: func(f *fixture) error {
			_, err := f.svc.BeginAssertion(t.Context(), nil, mfa.Ceremony(""), binding)
			return err
		}},
		{name: "FinishAssertion", action: mfasvc.ActionCeremonyRefused, call: func(f *fixture) error {
			_, err := f.svc.FinishAssertion(t.Context(), nil, mfa.Ceremony(""), binding, nil)
			return err
		}},
		{name: "FinishSignIn", action: mfasvc.ActionCeremonyRefused, call: func(f *fixture) error {
			_, err := f.svc.FinishSignIn(t.Context(), nil, nil)
			return err
		}},
		{name: "Passkeys", action: mfasvc.ActionListRefused, call: func(f *fixture) error {
			_, err := f.svc.Passkeys(t.Context(), nil)
			return err
		}},
		{name: "RemovePasskey", action: mfasvc.ActionRemoveRefused, call: func(f *fixture) error {
			return f.svc.RemovePasskey(t.Context(), nil, "pky-old")
		}},
		{name: "AddBreakGlassPerson", action: mfasvc.ActionAddRefused, call: func(f *fixture) error {
			_, _, err := f.svc.AddBreakGlassPerson(t.Context(), nil,
				principal.Input{Subject: "break-glass-two", DisplayName: "Break glass two", Kind: principal.KindPerson},
				newPasskey("new"))
			return err
		}},
		{name: "RotatePasskey", action: mfasvc.ActionRotateRefused, call: func(f *fixture) error {
			return f.svc.RotatePasskey(t.Context(), nil, glass, "pky-old", newPasskey("new"))
		}},
	}

	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newBreakGlassFixture(t)

			before := f.entryCount(t)

			if err := tc.call(f); !errors.Is(err, mfasvc.ErrMissingActor) {
				t.Fatalf("%s with a nil actor = %v, want ErrMissingActor", tc.name, err)
			}

			if after := f.entryCount(t); after != before+1 {
				t.Fatalf("%s with a nil actor: entries = %d, want %d (one denial entry)", tc.name, after, before+1)
			}

			got := f.nilActorEntries(t, tc.action)
			if len(got) != 1 {
				t.Fatalf("%s with a nil actor: %d entries of %s by %s with the cause \"no actor\", want 1",
					tc.name, len(got), tc.action, history.ServerSubject)
			}

			if e := got[0]; e.Outcome != audit.OutcomeDenied || e.Namespace != audit.ServerScope {
				t.Fatalf("%s with a nil actor: entry %s in %s, want %s in %s", tc.name,
					e.Outcome, e.Namespace, audit.OutcomeDenied, audit.ServerScope)
			}
		})
	}
}

// TestNilActorFailsClosed proves that a nil-Actor refusal whose entry cannot
// be written still refuses with ErrMissingActor.
func TestNilActorFailsClosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	rp, err := gowebauthn.New(externalURL)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	quiet, err := mfasvc.New(mfasvc.Config{
		Store: f.store, RP: rp, Audit: failingAuditor{}, Now: nil, Log: nil, Authorizer: nil, Reach: nil,
		FreshWindow: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	err = quiet.RemovePasskey(t.Context(), nil, "pky-old")
	if !errors.Is(err, mfasvc.ErrMissingActor) || !errors.Is(err, errAppend) {
		t.Fatalf("nil actor with no audit log: err = %v, want ErrMissingActor joined with the append error", err)
	}
}
