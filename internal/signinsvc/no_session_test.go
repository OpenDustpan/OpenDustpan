package signinsvc_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// storedAs returns the stored account corp:sub-1 with the kind kind.
func storedAs(t *testing.T, kind principal.Kind) serviceclass.Principal {
	t.Helper()

	record := newWorld().principal
	record.Kind = kind

	p, err := serviceclass.NewPrincipal(serviceclass.Fields{
		Record: record, Classification: serviceclass.Classification{}, Username: "", OwnerID: "", SignedIn: true,
	})
	if err != nil {
		t.Fatalf("stored account: %v", err)
	}

	return p
}

// decisionOn returns the decision of a sign-in of the stored account p, with no
// rule.
func decisionOn(t *testing.T, p serviceclass.Principal) serviceclass.Decision {
	t.Helper()

	d, err := serviceclass.ClassifySignIn(nil, p, serviceclass.Attempt{At: testNow(), By: "test", Username: ""})
	if err != nil {
		t.Fatalf("decision: %v", err)
	}

	return d
}

// TestServicePrincipalNoSession gives the service the answers of a store that
// lets a service principal through. The fake store of the sessions takes each
// session, so only the service can stop one.
func TestServicePrincipalNoSession(t *testing.T) {
	t.Parallel()

	person, service := storedAs(t, principal.KindPerson), storedAs(t, principal.KindService)

	for name, answer := range map[string]serviceclass.SignInResult{
		"the decision and the record say service": resultOf(service, decisionOn(t, service)),
		"only the record says service":            resultOf(service, decisionOn(t, person)),
		"only the decision says service":          resultOf(person, decisionOn(t, service)),
		"no decision":                             resultOf(person, serviceclass.Decision{}),
		"no answer":                               resultOf(serviceclass.Principal{}, serviceclass.Decision{}),
	} {
		for _, kind := range []session.MethodKind{session.MethodOIDC, session.MethodOAuth, session.MethodLDAP} {
			t.Run(name+" on "+string(kind), func(t *testing.T) {
				t.Parallel()

				w := newWorld()
				w.accounts.answer = &answer

				p := oidcProvider()
				p.Kind = kind

				_, err := w.service(t).Complete(t.Context(), requestOf(p, assertionOfKind(kind), nil))
				wantNoSession(t, w, err, signinsvc.ReasonNotTarget)
			})
		}
	}

	for name, breakGlass := range map[string]bool{"a local user": false, "a break-glass account": true} {
		t.Run("a passkey of "+name, func(t *testing.T) {
			t.Parallel()

			owner := localOwner()
			owner.Kind, owner.BreakGlass = principal.KindService, breakGlass

			w, req := newWorld(), passkeyRequest()
			req.Reason = "the identity provider is down"

			_, err := passkeyService(t, w, stateOf(owner, 1)).CompletePasskey(t.Context(), req)
			wantNoSession(t, w, err, signinsvc.ReasonPasskeyNotTarget)
		})
	}
}

func resultOf(p serviceclass.Principal, d serviceclass.Decision) serviceclass.SignInResult {
	return serviceclass.SignInResult{
		Principal: p, Decision: d, Ended: serviceclass.Ended{
			Agents: nil, Sessions: 0, Tokens: 0, Groups: 0, Grants: 0, Triggers: 0, RunningJobs: 0, WaitingJobs: 0,
		}, UsernameKept: false,
	}
}

// wantNoSession fails unless err is a refusal, w started no session, and the one
// entry is a denial with the reason.
func wantNoSession(t *testing.T, w *world, err error, reason string) {
	t.Helper()

	r := refusalOf(t, err)
	if r.Reason != reason || r.Answer != signinsvc.AnswerRefused {
		t.Errorf("refusal = %q %d, want %q refused", r.Reason, r.Answer, reason)
	}

	if len(w.starts) != 0 {
		t.Errorf("sessions = %d, want none", len(w.starts))
	}

	if len(w.entries) != 1 || w.entries[0].Outcome != audit.OutcomeDenied || reasonOf(&w.entries[0]) != reason {
		t.Errorf("entries = %+v, want one denial with the reason %q", w.entries, reason)
	}
}
