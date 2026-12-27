package sessionauth_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// glassMatch is a match of a break-glass session, whose request is recorded
// when recorded is true.
func glassMatch(recorded bool) session.Match {
	m := aliceMatch()
	m.Owner.BreakGlass, m.RequestRecorded = true, recorded

	return m
}

// TestBreakGlassNeedsARecordedRequest gives the checker the answer of a session
// service that skipped the entry of the request. The checker refuses it alone,
// except for the sign-out.
func TestBreakGlassNeedsARecordedRequest(t *testing.T) {
	t.Parallel()

	secret := newSecret(t)

	tests := map[string]struct {
		match   session.Match
		signOut bool
		refused bool
	}{
		"recorded":                 {match: glassMatch(true), signOut: false, refused: false},
		"not recorded":             {match: glassMatch(false), signOut: false, refused: true},
		"not recorded, a sign-out": {match: glassMatch(false), signOut: true, refused: false},
		"another person":           {match: aliceMatch(), signOut: false, refused: false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newChecker(t, &fakeSessions{err: nil, match: tc.match, entry: noEntry(), signOut: false, calls: 0})

			check := c.Authenticate
			if tc.signOut {
				check = c.AuthenticateSignOut
			}

			p, _, err := check(request(t, http.MethodGet, secret.Reveal(), nil))

			if tc.refused {
				checkUnrecorded(t, p, err)
			} else if err != nil || p.Subject != "corp:alice" {
				t.Fatalf("principal %q, err = %v, want a pass", p.Subject, err)
			}
		})
	}
}

// checkUnrecorded fails unless p is no principal and err is the refusal of a
// request with no entry.
func checkUnrecorded(t *testing.T, p identity.Principal, err error) {
	t.Helper()

	if !errors.Is(err, session.ErrRequestUnrecorded) || !errors.Is(err, namespace.ErrUnavailable) || p.Subject != "" {
		t.Fatalf("principal %q, err = %v, want no principal and ErrRequestUnrecorded", p.Subject, err)
	}
}

// TestEntryHoldsTheFactsOfTheRequest checks what the session service gets for the
// audit entry: the route pattern and never the path or the query, and the mark
// of the sign-out only from AuthenticateSignOut.
func TestEntryHoldsTheFactsOfTheRequest(t *testing.T) {
	t.Parallel()

	secret := newSecret(t)
	f := &fakeSessions{err: nil, match: glassMatch(true), entry: noEntry(), signOut: false, calls: 0}
	c := newChecker(t, f)

	const pattern = "GET /api/inventory/{name}"

	handler := requestid.WithRoute(pattern, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, _, err := c.Authenticate(r); err != nil {
			t.Errorf("Authenticate() = %v", err)
		}
	}))

	r := request(t, http.MethodGet, secret.Reveal(), nil)
	r.URL.RawQuery = "q=value-of-the-query"

	handler.ServeHTTP(httptest.NewRecorder(), r)

	if e := f.entry; f.signOut || len(e.Changes) != 2 || e.Changes[0].Key != session.ChangeMethod ||
		e.Changes[0].New != http.MethodGet || e.Changes[1].Key != session.ChangeRoute ||
		e.Changes[1].New != pattern || e.Channel != audit.ChannelConsole || e.SourceIP == "" {
		t.Fatalf("entry = %+v, sign-out %t, want the facts of the request", e, f.signOut)
	}

	if _, _, err := c.AuthenticateSignOut(request(t, http.MethodGet, secret.Reveal(), nil)); err != nil || !f.signOut {
		t.Fatalf("sign-out = %t, err = %v, want a call of AuthenticateSignOut", f.signOut, err)
	}
}

// noEntry is the entry of a fake that no request reached.
func noEntry() audit.Entry {
	var e audit.Entry

	return e
}
