package signinsvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// refusalOf returns the RefusedError in err, or fails the test.
func refusalOf(t *testing.T, err error) *signinsvc.RefusedError {
	t.Helper()

	r, ok := errors.AsType[*signinsvc.RefusedError](err)
	if !ok {
		t.Fatalf("error = %v, want a *RefusedError", err)
	}

	return r
}

// checkRefusedEntry fails unless w holds exactly one audit entry with the
// reason, the provider ID and the kind of the method, and the session never
// started.
func checkRefusedEntry(t *testing.T, w *world, reason, providerID string, kind session.MethodKind) {
	t.Helper()

	if len(w.starts) != 0 {
		t.Fatalf("the refused sign-in started %d sessions", len(w.starts))
	}

	if len(w.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(w.entries))
	}

	e := &w.entries[0]
	if got := reasonOf(e); got != reason {
		t.Errorf("audit reason = %q, want %q", got, reason)
	}

	if got := changeOf(e, "provider"); got != providerID {
		t.Errorf("audit provider = %q, want %q", got, providerID)
	}

	if got := changeOf(e, "method"); got != string(kind) {
		t.Errorf("audit method = %q, want %q", got, kind)
	}

	if e.Outcome == audit.OutcomeSuccess || e.Action != session.ActionSignIn {
		t.Errorf("audit entry = %s %s, want a refusal of the sign-in", e.Action, e.Outcome)
	}
}

// checkRefusalCause fails unless the refusal err holds the cause error, or
// the cause is nil. The cause reaches the caller in the refusal: the audit
// entry holds the reason alone.
func checkRefusalCause(t *testing.T, err, cause error) {
	t.Helper()

	if cause == nil {
		return
	}

	if !errors.Is(err, cause) || !strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("refusal %v does not hold the cause %v", err, cause)
	}
}

// assertionOfKind returns a valid Assertion of the provider corp for the
// method kind.
func assertionOfKind(kind session.MethodKind) session.Assertion {
	a := oidcAssertion()
	a.Method = kind

	if kind == session.MethodLDAP {
		a.Factors = []session.Factor{session.FactorPassword}
	}

	if kind == session.MethodOAuth || kind == session.MethodHeader {
		a.AuthTime, a.AuthTimeKnown = time.Time{}, false
	}

	return a
}

// TestCompleteStartsTheSession checks the good sign-in of each method that
// has a principal source: the source comes from the kind, the session names
// the provider, the entry holds the kind and the factors.
func TestCompleteStartsTheSession(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		kind   session.MethodKind
		source principal.Source
	}{
		{"openid connect", session.MethodOIDC, principal.SourceOIDC},
		{"plain oauth", session.MethodOAuth, principal.SourceOAuth},
		{"cas", session.MethodCAS, principal.SourceCAS},
		{"trusted header", session.MethodHeader, principal.SourceHeader},
		{"ldap", session.MethodLDAP, principal.SourceLDAP},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			p := oidcProvider()
			p.Kind = tc.kind

			res, err := w.service(t).Complete(t.Context(), requestOf(p, assertionOfKind(tc.kind), nil))
			if err != nil {
				t.Fatalf("Complete() = %v", err)
			}

			if res.Method != tc.kind || len(w.signInInputs) != 1 || w.signInInputs[0].Source != tc.source ||
				w.signInInputs[0].Subject != "corp:sub-1" || w.signInInputs[0].Create {
				t.Fatalf("result %+v, sign-in inputs %+v, want the kind %s with the source %s",
					res, w.signInInputs, tc.kind, tc.source)
			}

			if len(w.starts) != 1 || w.starts[0].Provider != "corp" || w.starts[0].PrincipalID != "prn-1" {
				t.Fatalf("starts = %+v, want one session of prn-1 at corp", w.starts)
			}

			if got := changeOf(&w.startEntries[0], "method"); got != string(tc.kind) {
				t.Errorf("session entry method = %q, want %q", got, tc.kind)
			}
		})
	}
}

// TestCompleteAnswersTheStoredGeneration checks that a sign-in of each method
// answers the session with the generation that the start answered. The access
// cookie takes the generation from this session.
func TestCompleteAnswersTheStoredGeneration(t *testing.T) {
	t.Parallel()

	for _, kind := range []session.MethodKind{session.MethodOIDC, session.MethodOAuth, session.MethodLDAP} {
		w := newWorld()
		p := oidcProvider()
		p.Kind = kind

		res, err := w.service(t).Complete(t.Context(), requestOf(p, assertionOfKind(kind), nil))
		if err != nil || res.Session.Generation != storedGeneration {
			t.Errorf("%s: generation %d, %v; want the stored %d", kind, res.Session.Generation, err, storedGeneration)
		}
	}
}

// TestSourceOfFailsClosed checks that an unknown, an empty and a local kind
// have no source, and that no kind defaults to oidc.
func TestSourceOfFailsClosed(t *testing.T) {
	t.Parallel()

	for _, kind := range []session.MethodKind{
		"", "unknown", "OIDC", "oidc ", session.MethodLocalPassword, session.MethodPasskey,
		session.MethodSAML,
	} {
		if src, ok := signinsvc.SourceOf(kind); ok || src != "" {
			t.Errorf("SourceOf(%q) = %q, %v, want no source", kind, src, ok)
		}
	}
}

// hostileCase is one hostile input of the route: a change of the provider
// of the route and of the Assertion, and the refusal that must follow.
type hostileCase struct {
	change func(p *signinsvc.Provider, a *session.Assertion)
	name   string
	reason string
	answer signinsvc.Answer
}

// hostileRouteCases returns the cases of TestCompleteRefusesAHostileRoute.
func hostileRouteCases() []hostileCase {
	failed := signinsvc.AnswerFailed

	return []hostileCase{
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.ProviderID = "other" },
			"provider mismatch", signinsvc.ReasonProviderMismatch, failed,
		},
		{func(_ *signinsvc.Provider, a *session.Assertion) {
			a.Method, a.AuthTimeKnown, a.AuthTime = session.MethodOAuth, false, time.Time{}
		}, "kind mismatch", signinsvc.ReasonMethodMismatch, failed},
		{
			func(p *signinsvc.Provider, _ *session.Assertion) { p.Kind = "" },
			"empty provider kind", signinsvc.ReasonProviderKind, failed,
		},
		{
			func(p *signinsvc.Provider, _ *session.Assertion) { p.Kind = "unknown" },
			"unknown provider kind", signinsvc.ReasonProviderKind, failed,
		},
		{
			func(p *signinsvc.Provider, _ *session.Assertion) { p.Kind = session.MethodLocalPassword },
			"local kind on a method route", signinsvc.ReasonProviderKind, failed,
		},
		{
			func(p *signinsvc.Provider, _ *session.Assertion) { p.ID = session.LocalProviderID },
			"local provider on a method route", signinsvc.ReasonProviderKind, failed,
		},
		{
			func(p *signinsvc.Provider, _ *session.Assertion) { p.ID = "housekeeping" },
			"provider with a reserved subject prefix", signinsvc.ReasonProviderKind, failed,
		},
		{
			func(p *signinsvc.Provider, _ *session.Assertion) { p.ID = "" },
			"empty provider ID", signinsvc.ReasonProviderKind, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Method = "" },
			"empty assertion kind", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Method = "unknown" },
			"unknown assertion kind", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Subject = "" },
			"empty subject", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Subject = "a\x00b" },
			"subject with a control character", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Subject = "a\u202eb" },
			"subject with a format character", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Subject = "a\u2028b" },
			"subject with a line separator", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.PrincipalID = "prn-other" },
			"method names a principal", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Groups = []string{"admins"} },
			"groups without GroupsPresent", signinsvc.ReasonAssertion, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.AuthTime = testNow().AddDate(0, 0, 1) },
			"authentication time in the future", signinsvc.ReasonAssertion, failed,
		},
		{
			func(p *signinsvc.Provider, a *session.Assertion) {
				p.Kind, a.Method = session.MethodSAML, session.MethodSAML
			},
			"method with no source", signinsvc.ReasonNoSource, failed,
		},
		{
			func(_ *signinsvc.Provider, a *session.Assertion) { a.Subject = strings.Repeat("a", 252) },
			"composed subject over the limit", signinsvc.ReasonSubjectLength, signinsvc.AnswerRefused,
		},
	}
}

// TestCompleteRefusesAHostileRoute sends an Assertion that does not belong to
// the route straight to the service, as if the method and the adapter had
// passed it. Each case must refuse, change no principal and start no session.
func TestCompleteRefusesAHostileRoute(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileRouteCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			p, a := oidcProvider(), oidcAssertion()
			tc.change(&p, &a)

			_, err := w.service(t).Complete(t.Context(), requestOf(p, a, nil))
			r := refusalOf(t, err)

			if r.Reason != tc.reason || r.Answer != tc.answer {
				t.Fatalf("refusal = %q %d, want %q %d", r.Reason, r.Answer, tc.reason, tc.answer)
			}

			if len(w.signInInputs) != 0 || len(w.disabled) != 0 {
				t.Fatalf("the refusal reached the principal service: %+v, disabled %v", w.signInInputs, w.disabled)
			}

			checkRefusedEntry(t, w, tc.reason, p.ID, p.Kind)
		})
	}
}

// TestCompleteRefusesAPrincipal checks each answer of the principal service
// that refuses a sign-in, and that the audit entry names the subject at the
// provider only after the checks of the Assertion passed.
func TestCompleteRefusesAPrincipal(t *testing.T) {
	t.Parallel()

	cases := []struct {
		err    error
		name   string
		reason string
	}{
		{principal.ErrNotFound, "no principal", signinsvc.ReasonNoPrincipal},
		{principal.ErrDisabled, "disabled principal", signinsvc.ReasonDisabled},
		{principal.ErrNotSignInTarget, "not a target", signinsvc.ReasonNotTarget},
		{principal.ErrInvalid, "invalid subject", signinsvc.ReasonSubject},
		{principal.ErrReservedSubject, "reserved subject", signinsvc.ReasonSubject},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			w.principalErr = fmt.Errorf("find: %w", tc.err)

			// A provider that makes accounts makes one for an unknown subject.
			p := oidcProvider()
			p.AutoCreate = false

			_, err := w.service(t).Complete(t.Context(), requestOf(p, oidcAssertion(), nil))
			r := refusalOf(t, err)

			if r.Reason != tc.reason || r.Answer != signinsvc.AnswerRefused {
				t.Fatalf("refusal = %q %d, want %q refused", r.Reason, r.Answer, tc.reason)
			}

			checkRefusedEntry(t, w, tc.reason, "corp", session.MethodOIDC)

			if e := &w.entries[0]; e.Outcome != audit.OutcomeDenied || e.IDPSubject != "sub-1" {
				t.Errorf("entry = %s with sub %q, want denied with the sub value", e.Outcome, e.IDPSubject)
			}
		})
	}
}

// TestCompleteStoreErrorIsNotARefusal checks that a failing store gives an
// error that is not a refusal, and starts no session.
func TestCompleteStoreErrorIsNotARefusal(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.principalErr = errStoreStopped

	_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
	if !errors.Is(err, errStoreStopped) {
		t.Fatalf("Complete() = %v, want the store error", err)
	}

	if signinsvc.IsRefusal(err) || len(w.starts) != 0 {
		t.Fatalf("error = %v with %d sessions, want an error that is not a refusal and no session", err, len(w.starts))
	}
}

// TestCompleteMethodRefusalOfAClientThatLeft refuses a sign-in of an identity
// provider for a client that closed its connection. The entry is written.
func TestCompleteMethodRefusalOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	w := newWorld()
	gone, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := w.service(t).Complete(gone, requestOf(oidcProvider(), oidcAssertion(), session.ErrMethodRejected))
	if !signinsvc.IsRefusal(err) || len(w.entries) != 1 || w.auditFailed != 0 {
		t.Fatalf("err = %v, entries = %d, failed appends = %d, want a refusal with its entry",
			err, len(w.entries), w.auditFailed)
	}
}

// TestCompleteMethodErrorReasons checks the audit reason of each error class
// of a method, with the provider ID and the method kind, and that "ID token
// was refused" belongs to the ID token error of OpenID Connect alone.
func TestCompleteMethodErrorReasons(t *testing.T) {
	t.Parallel()

	idToken := fmt.Errorf("%w: %w", session.ErrMethodAnswer, oauth.ErrIDToken)

	cases := []struct {
		err    error
		name   string
		kind   session.MethodKind
		reason string
	}{
		{session.ErrReplay, "replay", session.MethodOIDC, signinsvc.ReasonReplay},
		{session.ErrRequestBinding, "request binding", session.MethodOIDC, signinsvc.ReasonBinding},
		{session.ErrMethodUnavailable, "unavailable", session.MethodOIDC, signinsvc.ReasonUnavailable},
		{session.ErrProviderDisabled, "provider off", session.MethodOIDC, signinsvc.ReasonProviderOff},
		{session.ErrMethodRejected, "provider error", session.MethodOIDC, signinsvc.ReasonProviderError},
		{
			errors.Join(session.ErrDirectoryAddress, session.ErrMethodUnavailable),
			"address",
			session.MethodLDAP,
			signinsvc.ReasonDirectoryAddress,
		},
		{
			errors.Join(session.ErrDirectoryPlain, session.ErrMethodUnavailable),
			"plain",
			session.MethodLDAP,
			signinsvc.ReasonDirectoryPlain,
		},
		{session.ErrMethodRejected, "directory rejected", session.MethodLDAP, signinsvc.ReasonDirectoryRejected},
		{idToken, "id token of openid connect", session.MethodOIDC, signinsvc.ReasonOpenIDAnswer},
		{idToken, "id token error on plain oauth", session.MethodOAuth, signinsvc.ReasonAnswer},
		{session.ErrMethodAnswer, "answer of openid connect", session.MethodOIDC, signinsvc.ReasonAnswer},
		{session.ErrMethodAnswer, "answer of plain oauth", session.MethodOAuth, signinsvc.ReasonAnswer},
		{session.ErrInvalidAssertion, "invalid assertion", session.MethodOIDC, signinsvc.ReasonAssertion},
		{session.ErrMethodInput, "input", session.MethodOIDC, signinsvc.ReasonInput},
		{session.ErrUntrustedSource, "untrusted source", session.MethodHeader, signinsvc.ReasonUntrustedProxy},
		{session.ErrNoAssertion, "no assertion", session.MethodHeader, signinsvc.ReasonNoAssertion},
		{session.ErrGroupsMissing, "groups missing", session.MethodLDAP, signinsvc.ReasonGroupsMissing},
		{errDriver, "unknown class", session.MethodOIDC, signinsvc.ReasonMethodFailed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			p := oidcProvider()
			if tc.kind == session.MethodLDAP {
				p.AddressSetting = "--stored-ldap-allowed-ranges"
			}
			p.Kind = tc.kind

			var none session.Assertion

			_, err := w.service(t).Complete(t.Context(), requestOf(p, none, fmt.Errorf("method: %w", tc.err)))
			r := refusalOf(t, err)

			if r.Reason != tc.reason || r.Answer != signinsvc.AnswerFailed {
				t.Fatalf("refusal = %q %d, want %q failed", r.Reason, r.Answer, tc.reason)
			}

			checkRefusedEntry(t, w, tc.reason, "corp", tc.kind)
			checkRefusalSetting(t, &w.entries[0], tc.reason, p.AddressSetting)

			if tc.reason == signinsvc.ReasonOpenIDAnswer && tc.kind != session.MethodOIDC {
				t.Fatal("ID token was refused for a method that is not OpenID Connect")
			}

			if len(w.signInInputs) != 0 {
				t.Fatalf("a method error reached the principal service: %+v", w.signInInputs)
			}
		})
	}
}

// checkRefusalSetting checks that only a refused directory address names its setting.
func checkRefusalSetting(t *testing.T, entry *audit.Entry, reason, setting string) {
	t.Helper()

	want := ""
	if reason == signinsvc.ReasonDirectoryAddress {
		want = setting
	}
	if got := changeOf(entry, "setting"); got != want {
		t.Errorf("setting = %q, want %q", got, want)
	}
}

// TestMethodErrorLogHoldsNoRequestURL proves that the log line of a refused
// sign-in keeps the cause of a failed request and drops its URL, which can hold a
// ticket and a state. The method of the test keeps the URL in its error, as if
// the guard of each method had failed.
func TestMethodErrorLogHoldsNoRequestURL(t *testing.T) {
	t.Parallel()

	w := newWorld()

	cause := &url.Error{
		Op: "Get", URL: "https://cas.example/p3/serviceValidate?service=x%3Fstate%3Dthe-state&ticket=ST-the-ticket",
		Err: errDriver,
	}

	var none session.Assertion

	_, err := w.service(t).Complete(t.Context(),
		requestOf(oidcProvider(), none, fmt.Errorf("%w: call: %w", session.ErrMethodUnavailable, cause)))
	if !errors.Is(refusalOf(t, err), errDriver) {
		t.Fatalf("refusal = %v, want the cause", err)
	}

	got := w.logs.text()
	if !strings.Contains(got, "sign-in refused") || !strings.Contains(got, errDriver.Error()) {
		t.Fatalf("log = %q, want the refusal with its cause", got)
	}

	for _, secret := range []string{"ST-the-ticket", "the-state", "cas.example"} {
		if strings.Contains(got, secret) {
			t.Errorf("log = %q holds %q", got, secret)
		}
	}
}

// disabledCase is one input of a person that the provider reports as
// disabled.
type disabledCase struct {
	change       func(w *world, a *session.Assertion)
	name         string
	reason       string
	wantDisabled bool
	wantLookup   bool
}

// disabledCases returns the cases of TestCompleteSubjectDisabled.
func disabledCases() []disabledCase {
	return []disabledCase{
		{func(*world, *session.Assertion) {}, "principal found", signinsvc.ReasonSubjectDisabled, true, true},
		{
			func(w *world, _ *session.Assertion) { w.principalErr = principal.ErrNotFound },
			"no principal", signinsvc.ReasonDisableNoPrincipal, false, true,
		},
		{
			func(w *world, _ *session.Assertion) { w.principalErr = principal.ErrNotSignInTarget },
			"break-glass account", signinsvc.ReasonDisableNotTarget, false, true,
		},
		{
			func(w *world, _ *session.Assertion) { w.principalErr = principal.ErrReservedSubject },
			"reserved subject", signinsvc.ReasonDisableNotTarget, false, true,
		},
		{
			func(w *world, _ *session.Assertion) { w.principalErr = principal.ErrDisabled },
			"already disabled", signinsvc.ReasonSubjectDisabled, false, true,
		},
		{
			func(_ *world, a *session.Assertion) { a.ProviderID = "other" },
			"provider mismatch", signinsvc.ReasonProviderMismatch, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.Method = session.MethodOAuth },
			"kind mismatch", signinsvc.ReasonMethodMismatch, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.Subject = "" },
			"empty subject", signinsvc.ReasonAssertion, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.Subject = "a\nb" },
			"subject with a control character", signinsvc.ReasonAssertion, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.Subject = "a\u202eb" },
			"subject with a format character", signinsvc.ReasonAssertion, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.Subject = "a\u2028b" },
			"subject with a line separator", signinsvc.ReasonAssertion, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.PrincipalID = "prn-1" },
			"assertion names a principal", signinsvc.ReasonAssertion, false, false,
		},
		{
			func(_ *world, a *session.Assertion) { a.Subject = strings.Repeat("a", 252) },
			"composed subject over the limit", signinsvc.ReasonSubjectLength, false, false,
		},
	}
}

// TestCompleteSubjectDisabled checks the steps for a person that the
// provider reports as disabled: a principal that exists is disabled and its
// sessions end; no principal is ever made; a principal that the provider
// cannot manage is never disabled; a hostile Assertion disables nothing.
func TestCompleteSubjectDisabled(t *testing.T) {
	t.Parallel()

	disabledErr := fmt.Errorf("method: %w", session.ErrSubjectDisabled)

	for _, tc := range disabledCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			a := disabledAssertion()
			tc.change(w, &a)

			_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), a, disabledErr))
			r := refusalOf(t, err)

			if r.Reason != tc.reason || r.Answer != signinsvc.AnswerFailed {
				t.Fatalf("refusal = %q %d, want %q failed", r.Reason, r.Answer, tc.reason)
			}

			checkDisableCalls(t, w, &tc)
			checkRefusedEntry(t, w, tc.reason, "corp", session.MethodOIDC)
		})
	}
}

// checkDisableCalls fails unless w saw the lookups and the disable that tc
// wants, and no lookup that makes a principal.
func checkDisableCalls(t *testing.T, w *world, tc *disabledCase) {
	t.Helper()

	if got := len(w.signInInputs) == 1; got != tc.wantLookup {
		t.Fatalf("lookups = %d, want a lookup: %v", len(w.signInInputs), tc.wantLookup)
	}

	if tc.wantLookup && w.signInInputs[0].Create {
		t.Fatal("the disable path asked to make a principal")
	}

	if got := len(w.disabled) == 1 && len(w.bumped) == 1; got != tc.wantDisabled {
		t.Fatalf("disabled %v, bumped %v, want a disable: %v", w.disabled, w.bumped, tc.wantDisabled)
	}
}

// TestCompleteDisableFailure checks that a failed disable returns the store
// error, writes the refusal, and starts no session.
func TestCompleteDisableFailure(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.disableErr = errStoreStopped

	_, err := w.service(t).Complete(t.Context(),
		requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled))
	if !errors.Is(err, errStoreStopped) || signinsvc.IsRefusal(err) {
		t.Fatalf("Complete() = %v, want the error of the store", err)
	}

	checkRefusedEntry(t, w, signinsvc.ReasonDisableFailed, "corp", session.MethodOIDC)
}

// TestDisabledRefusalNamesNoReservedSubject reports a person as disabled whose
// subject the principal service refuses as reserved. The entry names the
// sign-in, and never the reserved subject.
func TestDisabledRefusalNamesNoReservedSubject(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.principalErr = principal.ErrReservedSubject

	_, err := w.service(t).Complete(t.Context(),
		requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled))
	if !signinsvc.IsRefusal(err) || len(w.entries) != 1 {
		t.Fatalf("Complete() = %v with %d entries, want a refusal with one entry", err, len(w.entries))
	}

	if got := w.entries[0].Subject; got != "sign-in:corp" {
		t.Errorf("subject of the entry = %q, want sign-in:corp", got)
	}
}

// TestCompleteStartRefusals checks the refusal for each error of the start of
// the session that is about the principal or the sign-in request.
func TestCompleteStartRefusals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		err    error
		name   string
		reason string
	}{
		{session.ErrPrincipalDisabled, "principal disabled after the lookup", signinsvc.ReasonDisabled},
		{session.ErrRequestBinding, "restore during the exchange", signinsvc.ReasonBinding},
		{session.ErrPrincipalNotFound, "principal gone after the lookup", signinsvc.ReasonNotTarget},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			w.startErr = tc.err

			_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
			if r := refusalOf(t, err); r.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", r.Reason, tc.reason)
			}
		})
	}
}

// TestCompleteProviderGone checks that a provider that went off between the first check
// and the start is a refused sign-in with one audit entry, and that the refusal keeps
// the cause for the adapter.
func TestCompleteProviderGone(t *testing.T) {
	t.Parallel()

	for startErr, reason := range map[error]string{
		session.ErrProviderDisabled: signinsvc.ReasonProviderOff,
		session.ErrProviderNotFound: signinsvc.ReasonProviderBinding,
	} {
		w := newWorld()
		w.startErr = startErr

		_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
		if got := refusalOf(t, err); got.Reason != reason || got.Answer != signinsvc.AnswerFailed {
			t.Fatalf("%v: refusal = %+v, want %q", startErr, got, reason)
		}

		checkRefusalCause(t, err, startErr)
		checkRefusedEntry(t, w, reason, "corp", session.MethodOIDC)
		if w.entries[0].IDPSubject != "sub-1" {
			t.Error("the refusal lost the subject")
		}
	}
}

// groupsAssertion returns a valid Assertion that carries one group.
func groupsAssertion() session.Assertion {
	a := oidcAssertion()
	a.GroupsPresent, a.Groups = true, []string{"admins"}

	return a
}

// TestCompleteGroupsWithoutApplier checks that with no applier no membership
// changes and the entry of the session says so.
func TestCompleteGroupsWithoutApplier(t *testing.T) {
	t.Parallel()

	w := newWorld()
	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if note := changeOf(&w.startEntries[0], "groups"); len(w.claims) != 0 || note == "" {
		t.Fatalf("claims %+v, note %q, want no claim and a note", w.claims, note)
	}
}

// TestCompleteGroupsWithApplier checks that the claims name the source, the
// provider and the principal.
func TestCompleteGroupsWithApplier(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort = true

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if len(w.claims) != 1 || w.claims[0].SourceID != "corp" || w.claims[0].PrincipalID != "prn-1" ||
		w.claims[0].Source != principal.MembershipSourceClaim || !w.claims[0].Present {
		t.Fatalf("claims = %+v, want the claims of corp for prn-1", w.claims)
	}
}

// TestCompleteGroupsEntryIsValid checks that the entry given to the applier is
// a valid server-scope change entry: a store refuses an entry with no scope,
// no time, no object or no outcome.
func TestCompleteGroupsEntryIsValid(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort = true

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if len(w.claimEntries) != 1 {
		t.Fatalf("applier calls = %d, want 1", len(w.claimEntries))
	}

	e := w.claimEntries[0]
	if e.Namespace != audit.ServerScope || e.At.IsZero() || e.Kind != audit.KindChange ||
		e.Object != "principal:prn-1" || e.Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry = %+v, want the server scope, a time, kind change, object principal:prn-1, outcome success", e)
	}
}

// TestCompleteGroupsError checks that an error of the applier starts no
// session.
func TestCompleteGroupsError(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.groupsErr = true, errStoreStopped

	_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil))
	if !errors.Is(err, errStoreStopped) || len(w.starts) != 0 {
		t.Fatalf("Complete() = %v with %d sessions, want the error and no session", err, len(w.starts))
	}
}

// TestCompleteNoGroupsInTheAssertion checks that an Assertion with no groups
// calls no applier.
func TestCompleteNoGroupsInTheAssertion(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort = true

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if len(w.claims) != 0 {
		t.Fatalf("claims = %+v, want none", w.claims)
	}
}

// TestCompleteGroupsRecordsTheRemovals checks that a sign-in whose claims
// remove and suspend members records the IDs of both with the source of the
// provider.
func TestCompleteGroupsRecordsTheRemovals(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.withRemovals = true, true
	w.groupsResult = principal.GroupClaimResult{
		Added: nil, Removed: []string{"grp-a"}, Suspended: []string{"grp-b"},
		Refused: nil, Unmapped: nil, NoMapping: false,
	}

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if len(w.removals) != 1 || w.removals[0].Kind != principal.RemovalSourceIdentityProvider ||
		w.removals[0].ID != "corp" {
		t.Fatalf("removals = %+v, want the removals of the provider corp", w.removals)
	}

	if len(w.removedIDs) != 1 || !slices.Equal(w.removedIDs[0], []string{"grp-a", "grp-b"}) {
		t.Fatalf("groups = %v, want grp-a and grp-b", w.removedIDs)
	}
}

// TestCompleteGroupsNoRemovalRecordsNothing checks that a sign-in that
// removes no member calls no recorder.
func TestCompleteGroupsNoRemovalRecordsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.withRemovals = true, true
	w.groupsResult = principal.GroupClaimResult{
		Added: []string{"grp-a"}, Removed: nil, Suspended: nil,
		Refused: nil, Unmapped: nil, NoMapping: false,
	}

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if len(w.removals) != 0 {
		t.Fatalf("removals = %+v, want none", w.removals)
	}
}

// TestCompleteGroupsRecordErrorGoesOn checks that a failure to record the
// removals does not refuse the sign-in: the service writes one ERROR line and
// one audit entry of the failed alert, then starts the session.
func TestCompleteGroupsRecordErrorGoesOn(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.withRemovals, w.removalsErr = true, true, errStoreStopped
	w.groupsResult = principal.GroupClaimResult{
		Added: nil, Removed: []string{"grp-a"}, Suspended: nil,
		Refused: nil, Unmapped: nil, NoMapping: false,
	}

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v, want the sign-in to go on", err)
	}

	if len(w.starts) != 1 {
		t.Fatalf("sessions = %d, want 1", len(w.starts))
	}

	if len(w.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(w.entries))
	}

	checkRemovalAlertFailureEntry(t, w.entries[0])

	if !strings.Contains(w.logs.text(), errcode.PrincipalRemovalAlertFailed) ||
		!strings.Contains(w.logs.text(), "identity-provider") {
		t.Fatalf("log = %q, want the code and the source kind", w.logs.text())
	}

	if w.auditFailed != 0 {
		t.Fatalf("audit failures = %d, want 0", w.auditFailed)
	}
}

// checkRemovalAlertFailureEntry fails unless e is the audit entry of the
// failed removal alert of the provider corp.
func checkRemovalAlertFailureEntry(t *testing.T, e audit.Entry) {
	t.Helper()

	if e.Action != principal.AuditActionMassRemovalAlert || e.Outcome != audit.OutcomeFailure ||
		e.Kind != audit.KindSecurity || e.Namespace != audit.ServerScope ||
		e.Subject != "identity-provider:corp" || e.Reason != errcode.PrincipalRemovalAlertFailed {
		t.Fatalf("audit entry = %+v, want the failure of the removal alert", e)
	}
}

// TestCompleteGroupsRecordAndAuditErrorsRefuseTheSignIn checks that the
// sign-in is refused when the audit entry of the failed alert fails too.
func TestCompleteGroupsRecordAndAuditErrorsRefuseTheSignIn(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.withRemovals, w.removalsErr = true, true, errStoreStopped
	w.auditErr = errStoreStopped
	w.groupsResult = principal.GroupClaimResult{
		Added: nil, Removed: []string{"grp-a"}, Suspended: nil,
		Refused: nil, Unmapped: nil, NoMapping: false,
	}

	_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), groupsAssertion(), nil))
	if !errors.Is(err, signinsvc.ErrRemovalAlertUnrecorded) || !errors.Is(err, errStoreStopped) {
		t.Fatalf("Complete() = %v, want the unrecorded alert and the audit error", err)
	}

	if len(w.starts) != 0 {
		t.Fatalf("sessions = %d, want 0", len(w.starts))
	}

	if w.auditFailed != 1 {
		t.Fatalf("audit failures = %d, want 1", w.auditFailed)
	}
}

// TestRefusalSurvivesAnAuditFailure checks that a failed audit write still
// refuses the sign-in and reports the failure.
func TestRefusalSurvivesAnAuditFailure(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.auditErr = errStoreStopped

	var none session.Assertion

	_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), none, session.ErrReplay))
	if r := refusalOf(t, err); r.Reason != signinsvc.ReasonReplay {
		t.Fatalf("reason = %q, want %q", r.Reason, signinsvc.ReasonReplay)
	}

	if w.auditFailed != 1 || len(w.starts) != 0 {
		t.Fatalf("audit failures %d, sessions %d, want 1 and 0", w.auditFailed, len(w.starts))
	}
}

// subjectLockLimit is the limit of the count of the subject from every source
// in the tests of the setting.
const subjectLockLimit = 3

// TestPasswordSubjectFailureLimitLocksAtTheLimit proves that the count of the
// subject from every source locks the person after exactly the limit of the
// setting, and that a limit outside the range refuses the sign-in before the
// method.
func TestPasswordSubjectFailureLimitLocksAtTheLimit(t *testing.T) {
	t.Parallel()

	t.Run("the limit", func(t *testing.T) {
		t.Parallel()
		checkSubjectLockAtTheLimit(t)
	})

	t.Run("outside the range", func(t *testing.T) {
		t.Parallel()
		checkSubjectFailureLimitOutsideTheRange(t)
	})

	t.Run("a zero limit is the default", func(t *testing.T) {
		t.Parallel()
		checkZeroSubjectFailureLimitIsTheDefault(t)
	})
}

// checkZeroSubjectFailureLimitIsTheDefault proves that a request with a limit
// of zero locks the person after exactly authgate.DefaultSubjectFailureLimit
// failures: one failure fewer still signs in.
func checkZeroSubjectFailureLimitIsTheDefault(t *testing.T) {
	t.Helper()

	below := newPasswordHarness(t, nil)
	below.subjectLimit = 0

	below.failTimes(t, "alice", authgate.DefaultSubjectFailureLimit-1)

	if _, err := below.signIn(t, "alice", "right"); err != nil {
		t.Fatalf("sign-in below the default limit = %v, want a session", err)
	}

	at := newPasswordHarness(t, nil)
	at.subjectLimit = 0

	at.failTimes(t, "alice", authgate.DefaultSubjectFailureLimit)

	_, err := at.signIn(t, "alice", "right")
	if got := refusalReason(t, err); got != signinsvc.ReasonSubjectLocked {
		t.Fatalf(
			"sign-in after %d failures = %q, want %q",
			authgate.DefaultSubjectFailureLimit,
			got,
			signinsvc.ReasonSubjectLocked,
		)
	}
}

// checkSubjectLockAtTheLimit proves that the count of the subject from every
// source locks the person after exactly subjectLockLimit failures.
func checkSubjectLockAtTheLimit(t *testing.T) {
	t.Helper()

	h := newPasswordHarness(t, nil)
	h.subjectLimit = subjectLockLimit

	h.failTimes(t, "alice", subjectLockLimit-1)

	if _, err := h.signIn(t, "alice", "right"); err != nil {
		t.Fatalf("sign-in below the limit = %v, want a session", err)
	}

	h.failTimes(t, "alice", subjectLockLimit)

	binds := h.dir.counts().binds

	_, err := h.signIn(t, "alice", "right")
	if got := refusalReason(t, err); got != signinsvc.ReasonSubjectLocked {
		t.Fatalf("sign-in after %d failures = %q, want %q", subjectLockLimit, got, signinsvc.ReasonSubjectLocked)
	}

	if !errors.Is(err, session.ErrMethodRejected) {
		t.Fatalf("err = %v, want the class of a wrong password", err)
	}

	if after := h.dir.counts().binds; after != binds {
		t.Fatalf("a locked person got %d binds, want none", after-binds)
	}

	before := h.dir.counts().binds

	if _, err := h.signIn(t, "bob", "wrong"); refusalReason(t, err) != signinsvc.ReasonDirectoryRejected {
		t.Fatalf("sign-in of another person = %v, want %q", err, signinsvc.ReasonDirectoryRejected)
	}

	if after := h.dir.counts().binds; after != before+1 {
		t.Fatalf("another person got %d binds, want 1", after-before)
	}
}

// checkSubjectFailureLimitOutsideTheRange proves that a limit outside the
// range refuses the sign-in before the method.
func checkSubjectFailureLimitOutsideTheRange(t *testing.T) {
	t.Helper()

	for _, limit := range []int{-1, 101} {
		h := newPasswordHarness(t, nil)
		h.subjectLimit = limit

		_, err := h.signIn(t, "alice", "right")
		if got := refusalReason(t, err); got != signinsvc.ReasonSubjectFailureLimit {
			t.Fatalf("sign-in with the limit %d = %q, want %q", limit, got, signinsvc.ReasonSubjectFailureLimit)
		}

		if v := h.dir.counts().verifies; v != 0 {
			t.Fatalf("the method was called %d times with the limit %d, want 0", v, limit)
		}
	}
}

// TestNewRefusesAMissingPort checks that each port is required.
func TestNewRefusesAMissingPort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		clear func(cfg *signinsvc.Config)
	}{
		{"provider bindings", func(cfg *signinsvc.Config) { cfg.Bindings = nil }},
		{"principals", func(cfg *signinsvc.Config) { cfg.Principals = nil }},
		{"accounts", func(cfg *signinsvc.Config) { cfg.Accounts = nil }},
		{"disabler", func(cfg *signinsvc.Config) { cfg.Disabler = nil }},
		{"generations", func(cfg *signinsvc.Config) { cfg.Generations = nil }},
		{"sessions", func(cfg *signinsvc.Config) { cfg.Sessions = nil }},
		{"audit log", func(cfg *signinsvc.Config) { cfg.Audit = nil }},
		{"temporary administrators", func(cfg *signinsvc.Config) { cfg.TempAdmins = nil }},
		{"logger", func(cfg *signinsvc.Config) { cfg.Logger = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			cfg := signinsvc.Config{
				Bindings:       w,
				Principals:     w,
				Accounts:       w,
				Disabler:       w,
				Generations:    w,
				Sessions:       w,
				Audit:          w,
				TempAdmins:     w,
				Groups:         nil,
				Removals:       nil,
				States:         nil,
				Locks:          nil,
				NameKeys:       nil,
				Logger:         slog.New(slog.DiscardHandler),
				OnAuditFailure: nil,
				SecondFactor:   nil, NextToSSO: nil,
			}
			tc.clear(&cfg)

			if _, err := signinsvc.New(cfg); !errors.Is(err, signinsvc.ErrMissingDependency) {
				t.Fatalf("New() = %v, want ErrMissingDependency", err)
			}
		})
	}
}

// lookupCase is one answer of a faulty lookup layer: a principal that the
// lookup returns with a nil error, or a failed read of the temporary
// administrators. cause is the error that the refusal must hold, or nil.
type lookupCase struct {
	change func(w *world)
	cause  error
	name   string
}

// hostileLookups returns the answers that the service must never sign in or
// disable for the subject corp:sub-1, one for each condition of the check.
func hostileLookups() []lookupCase {
	return []lookupCase{
		{func(w *world) { w.principal.Subject = "other:sub-9" }, nil, "other subject"},
		{func(w *world) { w.principal.Kind = principal.KindService }, nil, "not a person"},
		{func(w *world) { w.principal.Namespace = "team-a" }, nil, "principal of a namespace"},
		{func(w *world) { w.principal.BreakGlass = true }, nil, "break-glass account"},
		{func(w *world) { w.tempAdmin = true }, nil, "temporary administrator"},
		{
			func(w *world) { w.tempAdminErr = errStoreStopped }, errStoreStopped,
			"temporary administrator read failed",
		},
	}
}

// TestCompleteSubjectDisabledChecksTheLookup sends the answers that the
// lookup layer should never give, with a nil error, to the disable step. The
// step must disable and bump nothing, as if the lookup layer had failed. A
// failed read of the temporary administrators has its own reason, and the
// refusal holds the read error.
func TestCompleteSubjectDisabledChecksTheLookup(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileLookups() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			tc.change(w)

			reason := signinsvc.ReasonDisableNotTarget
			if tc.cause != nil {
				reason = signinsvc.ReasonTargetLookup
			}

			_, err := w.service(t).Complete(t.Context(),
				requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled))
			r := refusalOf(t, err)

			if r.Reason != reason {
				t.Fatalf("reason = %q, want %q", r.Reason, reason)
			}

			if !errors.Is(err, session.ErrSubjectDisabled) {
				t.Fatalf("the refusal holds no method error: %v", err)
			}

			checkRefusalCause(t, err, tc.cause)
			checkCauseLogged(t, w, tc.cause)

			if len(w.disabled) != 0 || len(w.bumped) != 0 {
				t.Fatalf("disabled %v, bumped %v, want none", w.disabled, w.bumped)
			}

			checkRefusedEntry(t, w, reason, "corp", session.MethodOIDC)
		})
	}
}

// TestCompleteChecksTheLookup sends the same answers to the success path.
// The service must refuse and start no session. A failed read of the
// temporary administrators has its own reason, and the refusal holds the
// read error.
func TestCompleteChecksTheLookup(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileLookups() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			tc.change(w)

			reason := signinsvc.ReasonNotTarget
			if tc.cause != nil {
				reason = signinsvc.ReasonTargetLookup
			}

			_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
			r := refusalOf(t, err)

			if r.Reason != reason {
				t.Fatalf("reason = %q, want %q", r.Reason, reason)
			}

			checkRefusalCause(t, err, tc.cause)

			checkRefusedEntry(t, w, reason, "corp", session.MethodOIDC)

			// A failed read is a fault, not a decision about the person.
			answer, outcome := signinsvc.AnswerRefused, audit.OutcomeDenied
			if tc.cause != nil {
				answer, outcome = signinsvc.AnswerFailed, audit.OutcomeFailure
			}

			if r.Answer != answer || w.entries[0].Outcome != outcome {
				t.Fatalf("answer %v, outcome %q, want %v, %q", r.Answer, w.entries[0].Outcome, answer, outcome)
			}

			checkCauseLogged(t, w, tc.cause)
		})
	}
}

// checkCauseLogged fails unless the log of w names the type of the cause and
// does not hold its text: the text of a store error can hold driver text. It
// does nothing for a nil cause.
func checkCauseLogged(t *testing.T, w *world, cause error) {
	t.Helper()

	if cause == nil {
		return
	}

	logs := w.logs.text()

	if strings.Contains(logs, cause.Error()) {
		t.Fatalf("the log holds the text of the cause %q: %s", cause, logs)
	}

	if !strings.Contains(logs, "*errors.errorString") {
		t.Fatalf("the log does not name the type of the cause: %s", logs)
	}
}

// TestCompleteDisableLastAdministrator checks that a disable that the store
// refuses to keep the last administrator is a refusal with an audit entry.
func TestCompleteDisableLastAdministrator(t *testing.T) {
	t.Parallel()

	for _, storeErr := range []error{access.ErrLastSiteAdministrator, principal.ErrNoWorkingBreakGlass} {
		w := newWorld()
		w.disableErr = fmt.Errorf("disable: %w", storeErr)

		_, err := w.service(t).Complete(t.Context(),
			requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled))
		if r := refusalOf(t, err); r.Reason != signinsvc.ReasonDisableLastAdmin || r.Answer != signinsvc.AnswerFailed {
			t.Fatalf("refusal = %q %d, want %q failed", r.Reason, r.Answer, signinsvc.ReasonDisableLastAdmin)
		}

		checkRefusedEntry(t, w, signinsvc.ReasonDisableLastAdmin, "corp", session.MethodOIDC)
	}
}

// TestCompleteRefusesAFailedTemporaryAdministratorRead sends the error of a
// failed read of the temporary administrators from the principal step. The
// service must refuse with the coded reason, write a failure entry, keep the
// cause, log it and start no session.
func TestCompleteRefusesAFailedTemporaryAdministratorRead(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.principalErr = fmt.Errorf("%w: principal:p1: %w", principal.ErrTempAdminRead, errStoreStopped)

	_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
	r := refusalOf(t, err)

	if r.Reason != signinsvc.ReasonTargetLookup || r.Answer != signinsvc.AnswerFailed {
		t.Fatalf("refusal = %q %v, want %q failed", r.Reason, r.Answer, signinsvc.ReasonTargetLookup)
	}

	checkRefusalCause(t, err, errStoreStopped)
	checkCauseLogged(t, w, errStoreStopped)
	checkRefusedEntry(t, w, signinsvc.ReasonTargetLookup, "corp", session.MethodOIDC)

	if w.entries[0].Outcome != audit.OutcomeFailure {
		t.Fatalf("outcome = %q, want %q", w.entries[0].Outcome, audit.OutcomeFailure)
	}

	if len(w.starts) != 0 {
		t.Fatalf("sessions started = %d, want none", len(w.starts))
	}
}

// TestCompleteDisabledRefusesAFailedTemporaryAdministratorRead sends the error
// of a failed read of the temporary administrators from the principal step of
// the disable path. The service must refuse with the coded reason, write a
// failure entry, keep the cause, log the cause type only, and disable nothing.
func TestCompleteDisabledRefusesAFailedTemporaryAdministratorRead(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.principalErr = fmt.Errorf("%w: principal:p1: %w", principal.ErrTempAdminRead, errStoreStopped)

	_, err := w.service(t).Complete(t.Context(),
		requestOf(oidcProvider(), disabledAssertion(), fmt.Errorf("method: %w", session.ErrSubjectDisabled)))
	if !signinsvc.IsRefusal(err) {
		t.Fatalf("Complete() = %v, want a refusal", err)
	}

	r := refusalOf(t, err)

	if r.Reason != signinsvc.ReasonTargetLookup || r.Answer != signinsvc.AnswerFailed {
		t.Fatalf("refusal = %q %v, want %q failed", r.Reason, r.Answer, signinsvc.ReasonTargetLookup)
	}

	checkRefusalCause(t, err, errStoreStopped)
	checkCauseLogged(t, w, errStoreStopped)
	checkRefusedEntry(t, w, signinsvc.ReasonTargetLookup, "corp", session.MethodOIDC)

	if w.entries[0].Outcome != audit.OutcomeFailure {
		t.Fatalf("outcome = %q, want %q", w.entries[0].Outcome, audit.OutcomeFailure)
	}

	if len(w.disabled) != 0 || len(w.bumped) != 0 {
		t.Fatalf("disabled %v, bumped %v, want nothing", w.disabled, w.bumped)
	}
}

func TestCompleteDisableNeedsNotice(t *testing.T) {
	t.Parallel()
	// The account can change after the sign-in target check.
	w := newWorld()
	w.disableErr = principal.ErrBreakGlassNeedsNotice
	_, err := w.service(t).
		Complete(t.Context(), requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled))
	if !errors.Is(err, principal.ErrBreakGlassNeedsNotice) || len(w.disabled) != 0 || len(w.bumped) != 0 {
		t.Fatal("the generic disable must stop before it ends sessions")
	}
	checkRefusedEntry(t, w, signinsvc.ReasonDisableFailed, "corp", session.MethodOIDC)
}

// TestCompleteLDAPGroupsUseTheLDAPSource checks that the group values of an
// LDAP sign-in change the memberships of the source ldap, and that the
// removals count for the alert with the kind identity-provider and the ID
// of the LDAP provider.
func TestCompleteLDAPGroupsUseTheLDAPSource(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.withRemovals = true, true
	w.groupsResult = principal.GroupClaimResult{
		Added: nil, Removed: []string{"grp-a"}, Suspended: nil, Refused: nil, Unmapped: nil, NoMapping: false,
	}
	w.principal.Subject = ldapID + ":sub-alice"

	a := ldapAssertion("sub-alice", "alice")
	a.GroupsPresent, a.Groups = true, []string{"eng"}

	if _, err := w.service(t).Complete(t.Context(), requestOf(ldapProvider(), a, nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if len(w.claims) != 1 || w.claims[0].Source != principal.MembershipSourceLDAP ||
		w.claims[0].SourceID != ldapID || !w.claims[0].Present {
		t.Fatalf("claims = %+v, want the claims of the source ldap and the provider %q", w.claims, ldapID)
	}

	want := principal.RemovalSource{Kind: principal.RemovalSourceIdentityProvider, ID: ldapID}
	if len(w.removals) != 1 || w.removals[0] != want {
		t.Fatalf("removal sources = %+v, want %+v", w.removals, want)
	}
}

// TestCompleteSubjectMissingReason checks that an answer of a plain OAuth 2.0
// provider with no subject gives a refusal with its own code in one audit
// entry, and the answer of a failed sign-in, which tells the browser nothing.
func TestCompleteSubjectMissingReason(t *testing.T) {
	t.Parallel()

	w := newWorld()
	p := oidcProvider()
	p.Kind = session.MethodOAuth

	var none session.Assertion

	cause := fmt.Errorf("%w: %w", session.ErrMethodAnswer, oauth.ErrSubjectMissing)

	_, err := w.service(t).Complete(t.Context(), requestOf(p, none, cause))
	r := refusalOf(t, err)

	if r.Reason != errcode.SignInSubjectMissing || r.Answer != signinsvc.AnswerFailed {
		t.Fatalf("refusal = %q %d, want %q failed", r.Reason, r.Answer, errcode.SignInSubjectMissing)
	}

	checkRefusedEntry(t, w, "sign-in.subject-missing", "corp", session.MethodOAuth)
	checkRefusalCause(t, err, oauth.ErrSubjectMissing)

	if len(w.signInInputs) != 0 {
		t.Fatalf("an answer with no subject reached the principal service: %+v", w.signInInputs)
	}
}

// TestCompleteUntrustedProxyCodeAndPeer checks that a sign-in with a trusted
// header that does not come from a proxy of the provider gives a refusal with
// its own code, and one audit entry with the address of the connection.
func TestCompleteUntrustedProxyCodeAndPeer(t *testing.T) {
	t.Parallel()

	w := newWorld()
	p := oidcProvider()
	p.Kind = session.MethodHeader

	var none session.Assertion

	cause := fmt.Errorf("%w: test", session.ErrUntrustedSource)
	req := requestOf(p, none, cause)
	req.Peer = netip.MustParseAddr("203.0.113.9")

	_, err := w.service(t).Complete(t.Context(), req)
	r := refusalOf(t, err)

	if r.Reason != errcode.SignInUntrustedProxy || r.Answer != signinsvc.AnswerFailed {
		t.Fatalf("refusal = %q %d, want %q failed", r.Reason, r.Answer, errcode.SignInUntrustedProxy)
	}

	checkRefusedEntry(t, w, "sign-in.untrusted-proxy", "corp", session.MethodHeader)
	checkRefusalCause(t, err, session.ErrUntrustedSource)

	if got := changeOf(&w.entries[0], "peer"); got != "203.0.113.9" {
		t.Errorf("audit peer = %q, want 203.0.113.9", got)
	}
}

// TestCompleteRefusalOfAClientThatLeft refuses a sign-in for a client that
// closed its connection. The entry of the refusal is written.
func TestCompleteRefusalOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	w := newWorld()
	gone, cancel := context.WithCancel(t.Context())
	cancel()

	var none session.Assertion

	_, err := w.service(t).Complete(gone, requestOf(oidcProvider(), none, session.ErrReplay))
	if !signinsvc.IsRefusal(err) || len(w.entries) != 1 || w.auditFailed != 0 {
		t.Fatalf("err = %v, entries = %d, failed appends = %d, want a refusal with its entry",
			err, len(w.entries), w.auditFailed)
	}
}
