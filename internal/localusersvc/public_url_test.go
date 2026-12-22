package localusersvc_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/localuser/blocklist"
)

// offCause is a cause of no console sign-in, with the source of the policy
// and the error of a password check.
type offCause struct {
	cause  consolesignin.Condition
	source localusersvc.Source
	err    error
}

// offCauses returns the four causes of no console sign-in.
func offCauses() []offCause {
	return []offCause{
		{consolesignin.NoPublicURL, localusersvc.SourceNoPublicURL, localuser.ErrPublicURLRequired},
		{consolesignin.PublicURLNotUsable, localusersvc.SourcePublicURLNotUsable, localuser.ErrPublicURLNotUsable},
		{consolesignin.NoSessions, localusersvc.SourceNoSessions, localuser.ErrStoreKeepsNoSessions},
		{consolesignin.NoProviders, localusersvc.SourceNoProviders, localuser.ErrStoreKeepsNoProviders},
	}
}

// noPublicURLService returns a service over the store of the fixture for a
// server that has no console sign-in, for the cause.
func (f *fixture) noPublicURLService(t *testing.T, cause consolesignin.Condition) *localusersvc.Service {
	t.Helper()

	svc, err := f.serviceWithSignIn(cause)
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// serviceWith returns a new service over the store of the fixture with the
// console sign-in condition c.
func (f *fixture) serviceWithSignIn(c consolesignin.Condition) (*localusersvc.Service, error) {
	return localusersvc.New(localusersvc.Config{
		ConsoleSignIn: c,
		Log:           nil,
		Store:         f.store,
		Principals:    f.principals,
		Hasher:        f.hasher,
		Blocklist:     blocklist.Embedded(),
		Audit:         f.store,
		Locks:         f.store,
		Keys:          f.store,
		Settings:      f.settings,
		SSO:           func(context.Context) (bool, error) { return false, nil },
		Reach:         f.storeReach(),
		Subjects:      f.store,
		Kind:          installation.KindProduction,
		Now:           nil,
		MFA:           nil,
	})
}

// TestPolicyShowsThePublicURLCause proves that a server with no console
// sign-in shows the password sign-in as off with the cause as the source,
// whatever the setting and the identity provider say. Each case sends the
// hostile value directly to the policy.
func TestPolicyShowsThePublicURLCause(t *testing.T) {
	t.Parallel()

	for _, cause := range offCauses() {
		for _, setting := range []string{"", "true", "false"} {
			t.Run(string(cause.cause)+"/"+setting, func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)
				f.settings.values[localuser.SettingEnabled] = setting

				p, err := f.noPublicURLService(t, cause.cause).Policy(t.Context())
				if err != nil {
					t.Fatalf("policy: %v", err)
				}

				if p.Enabled || p.EnabledSource != cause.source {
					t.Fatalf("policy = enabled %v from %q, want off from %q", p.Enabled, p.EnabledSource, cause.source)
				}
			})
		}
	}

	// A server with a public URL keeps the old values: the guard is the only
	// reason for the new source.
	f := newFixture(t)

	p, err := f.svc.Policy(t.Context())
	if err != nil || !p.Enabled || p.EnabledSource != localusersvc.SourceDefault {
		t.Fatalf("policy with a public URL = %+v, %v; want on from the default", p, err)
	}
}

// TestPublicURLRefusesEachPasswordCheck proves that the service of a server
// with no public URL refuses the sign-in, the redeem and the reset with
// ErrPublicURLRequired, changes nothing and writes a denied entry. The setting
// is on: it does not turn the check back on. The refusal comes before the
// look-up of the code and of the user name, so a hostile code or name gets the
// same answer.
func TestPublicURLRefusesEachPasswordCheck(t *testing.T) {
	t.Parallel()

	for _, cause := range offCauses() {
		t.Run(string(cause.cause), func(t *testing.T) {
			t.Parallel()
			checkPasswordChecksRefused(t, cause.cause, cause.err)
		})
	}
}

// checkPasswordChecksRefused runs each password check on a service with the
// cause and wants the error want for each one.
func checkPasswordChecksRefused(t *testing.T, cause consolesignin.Condition, want error) {
	t.Helper()

	f := newFixture(t)
	f.settings.values[localuser.SettingEnabled] = "true"
	c := f.mustCreate(t, "alice", "")
	off := f.noPublicURLService(t, cause)

	checks := []struct {
		run  func() error
		name string
	}{
		{name: "redeem a good code", run: func() error {
			return off.Redeem(t.Context(), base(""), c.SetUp.Text, goodPassword)
		}},
		{name: "redeem an unknown code", run: func() error {
			return off.Redeem(t.Context(), base(""), "not-a-code", goodPassword)
		}},
		{name: "sign in", run: func() error {
			_, err := off.SignIn(t.Context(), base(""), "alice", goodPassword)

			return err
		}},
		{name: "sign in with an unknown name", run: func() error {
			_, err := off.SignIn(t.Context(), base(""), "no-such-name", goodPassword)

			return err
		}},
		{name: "reset", run: func() error {
			_, err := off.StartReset(t.Context(), admin(), c.Principal.ID, localusersvc.ResetInput{
				Reason: "e2e", RevokeAccessTokens: false,
			})

			return err
		}},
	}

	for _, tc := range checks {
		if err := tc.run(); !errors.Is(err, want) {
			t.Fatalf("%s = %v, want %v", tc.name, err, want)
		}
	}

	// The refusals did not use the code: the same code still sets a password
	// on a server that has a console sign-in.
	if err := f.svc.Redeem(t.Context(), base(""), c.SetUp.Text, goodPassword); err != nil {
		t.Fatalf("redeem on the server with a console sign-in: %v", err)
	}

	refused := 0

	for _, action := range []string{
		localusersvc.ActionResetRefused, localusersvc.ActionSignInPasswordFails, localusersvc.ActionResetCreated,
	} {
		entries := f.entriesWith(t, action)
		for i := range entries {
			if entries[i].Outcome == audit.OutcomeDenied {
				refused++
			}
		}
	}

	if refused != len(checks) {
		t.Fatalf("denied entries = %d, want %d", refused, len(checks))
	}
}

// TestNewRefusesAnUnknownConsoleSignIn proves that New fails closed on a
// condition that is empty or unknown: no such service turns the password
// sign-in on.
func TestNewRefusesAnUnknownConsoleSignIn(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for _, c := range []consolesignin.Condition{"", "unknown", "PROVIDER", "stored "} {
		if _, err := f.serviceWithSignIn(c); !errors.Is(err, localusersvc.ErrMissingDependency) {
			t.Errorf("New with %q = %v, want ErrMissingDependency", c, err)
		}
	}
}

// TestConsoleSignInErrorFailsClosed proves the error of each cause and that
// an unknown cause gets the error of a missing public URL.
func TestConsoleSignInErrorFailsClosed(t *testing.T) {
	t.Parallel()

	for _, cause := range offCauses() {
		if got := localusersvc.ConsoleSignInError(cause.cause); !errors.Is(got, cause.err) {
			t.Errorf("ConsoleSignInError(%q) = %v, want %v", cause.cause, got, cause.err)
		}
	}

	for _, c := range []consolesignin.Condition{"", "unknown", consolesignin.Stored} {
		if got := localusersvc.ConsoleSignInError(c); !errors.Is(got, localuser.ErrPublicURLRequired) {
			t.Errorf("ConsoleSignInError(%q) = %v, want ErrPublicURLRequired", c, got)
		}
	}
}
