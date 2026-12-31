package sessionauth_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// stepNow is the time of the step cases.
func stepNow() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() }

// stepWindow is the window of the step cases.
const stepWindow = 15 * time.Minute

// factOf returns a fresh fact of the kind k, age old at stepNow.
func factOf(k session.FreshKind, age time.Duration) sessionauth.FreshFact {
	return sessionauth.FreshFact{MFAAt: time.Time{}, At: stepNow().Add(-age), Kind: k}
}

// personFacts returns the facts of a person who signed in with m, has no
// factor, in an installation with no SSO provider and with MFA not required.
func personFacts(m sessionauth.StepMethod) sessionauth.StepFacts {
	return sessionauth.StepFacts{
		Owner: principal.KindPerson, Method: m, HasFactor: false, SSOProviderExists: false, RequireForAll: false,
		MFAOn: false,
	}
}

// with returns s changed by f.
func with(s sessionauth.StepFacts, f func(*sessionauth.StepFacts)) sessionauth.StepFacts {
	f(&s)

	return s
}

// TestCheckStep proves the steps that pass: each kind of fact for the
// methods where it counts.
func TestCheckStep(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		fact  sessionauth.FreshFact
		facts sessionauth.StepFacts
	}{
		{
			"a local password of a person with no factor", factOf(session.FreshPassword, time.Minute),
			personFacts(sessionauth.StepMethodLocal),
		},
		{
			"a directory password of a person with no factor", factOf(session.FreshPassword, time.Minute),
			personFacts(sessionauth.StepMethodDirectory),
		},
		{
			"a passkey of a local user", factOf(session.FreshPasskey, time.Minute),
			personFacts(sessionauth.StepMethodLocal),
		},
		{
			"a password and a factor", factOf(session.FreshMFA, time.Minute),
			with(personFacts(sessionauth.StepMethodLocal), func(s *sessionauth.StepFacts) { s.HasFactor = true }),
		},
		{
			"a new OIDC, SAML or CAS sign-in", factOf(session.FreshSSO, time.Minute),
			personFacts(sessionauth.StepMethodSSO),
		},
		{
			"a passkey of a plain OAuth 2.0 person", factOf(session.FreshPasskey, time.Minute),
			with(personFacts(sessionauth.StepMethodOwnFactor), func(s *sessionauth.StepFacts) { s.HasFactor = true }),
		},
		{
			"a fact at the end of the window", factOf(session.FreshSSO, stepWindow),
			personFacts(sessionauth.StepMethodSSO),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := sessionauth.CheckStep(tc.fact, tc.facts, stepNow(), stepWindow); got != sessionauth.StepPassed {
				t.Fatalf("CheckStep = %d, want StepPassed", got)
			}
		})
	}
}

// TestCheckStepHostile proves that each fact that must not give a step gets
// no step, and the refusal that it gets. Each case removes one guard.
func TestCheckStepHostile(t *testing.T) {
	t.Parallel()

	local := personFacts(sessionauth.StepMethodLocal)
	withFactor := with(local, func(s *sessionauth.StepFacts) { s.HasFactor = true })
	oauth := personFacts(sessionauth.StepMethodOwnFactor)
	password := factOf(session.FreshPassword, time.Minute)

	cases := []struct {
		name   string
		fact   sessionauth.FreshFact
		facts  sessionauth.StepFacts
		window time.Duration
		want   sessionauth.StepVerdict
	}{
		{"a password alone of a person with a factor", password, withFactor, stepWindow, sessionauth.StepStale},
		{
			"a password alone while an SSO provider exists", password,
			with(local, func(s *sessionauth.StepFacts) { s.SSOProviderExists = true }), stepWindow,
			sessionauth.StepNoFactor,
		},
		{
			"a password alone while MFA is required for all", password,
			with(local, func(s *sessionauth.StepFacts) { s.RequireForAll = true }), stepWindow,
			sessionauth.StepNoFactor,
		},
		{
			"a plain OAuth 2.0 sign-in with no factor", factOf(session.FreshSSO, time.Minute), oauth, stepWindow,
			sessionauth.StepNoFactor,
		},
		{
			"a plain OAuth 2.0 sign-in with a factor", factOf(session.FreshSSO, time.Minute),
			with(oauth, func(s *sessionauth.StepFacts) { s.HasFactor = true }), stepWindow, sessionauth.StepStale,
		},
		{"a password of a plain OAuth 2.0 person", password, oauth, stepWindow, sessionauth.StepNoFactor},
		{
			"an SSO fact of a local user", factOf(session.FreshSSO, time.Minute), withFactor, stepWindow,
			sessionauth.StepStale,
		},
		{
			"a password of an SSO person", password, personFacts(sessionauth.StepMethodSSO), stepWindow,
			sessionauth.StepStale,
		},
		{
			"a passkey of an agent", factOf(session.FreshPasskey, time.Minute),
			with(withFactor, func(s *sessionauth.StepFacts) { s.Owner = principal.KindAgent }), stepWindow,
			sessionauth.StepRefused,
		},
		{
			"a passkey of a service", factOf(session.FreshPasskey, time.Minute),
			with(withFactor, func(s *sessionauth.StepFacts) { s.Owner = principal.KindService }), stepWindow,
			sessionauth.StepRefused,
		},
		{
			"a passkey of an unknown method", factOf(session.FreshPasskey, time.Minute),
			with(withFactor, func(s *sessionauth.StepFacts) { s.Method = sessionauth.StepMethodUnknown }),
			stepWindow, sessionauth.StepRefused,
		},
		{
			"no fact",
			sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
			withFactor,
			stepWindow,
			sessionauth.StepStale,
		},
		{
			"a kind of another version", factOf("webauthn", time.Minute), withFactor, stepWindow,
			sessionauth.StepStale,
		},
		{
			"an old passkey", factOf(session.FreshPasskey, stepWindow+time.Millisecond), withFactor, stepWindow,
			sessionauth.StepStale,
		},
		{
			"a passkey after now", factOf(session.FreshPasskey, -time.Second), withFactor, stepWindow,
			sessionauth.StepStale,
		},
		{"a window of 0", factOf(session.FreshPasskey, 0), withFactor, 0, sessionauth.StepStale},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := sessionauth.CheckStep(tc.fact, tc.facts, stepNow(), tc.window); got != tc.want {
				t.Fatalf("CheckStep = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestStepMethodOf proves the group of each method kind. Plain OAuth 2.0 and
// the trusted header need a factor of the server, and an unknown kind gets
// no step.
func TestStepMethodOf(t *testing.T) {
	t.Parallel()

	cases := map[session.MethodKind]sessionauth.StepMethod{
		session.MethodLocalPassword: sessionauth.StepMethodLocal,
		session.MethodPasskey:       sessionauth.StepMethodLocal,
		session.MethodLDAP:          sessionauth.StepMethodDirectory,
		session.MethodOIDC:          sessionauth.StepMethodSSO,
		session.MethodSAML:          sessionauth.StepMethodSSO,
		session.MethodCAS:           sessionauth.StepMethodSSO,
		session.MethodOAuth:         sessionauth.StepMethodOwnFactor,
		session.MethodHeader:        sessionauth.StepMethodOwnFactor,
		"":                          sessionauth.StepMethodUnknown,
		"kerberos":                  sessionauth.StepMethodUnknown,
	}

	for kind, want := range cases {
		if got := sessionauth.StepMethodOf(kind); got != want {
			t.Errorf("StepMethodOf(%q) = %d, want %d", kind, got, want)
		}
	}
}
