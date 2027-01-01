package tfe_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestRefuseAgentTokenGuards gives refuseAgentToken a pool ID, a namespace and
// an object that the resolver of the route never gives, as if the resolver
// had passed them. Each row changes one value of a correct request. Only the
// correct row gets the refusal and its audit entry. The other rows answer 500
// and write no entry and no token.
//
// Defense in depth: the resolver checks the same values; this test does not
// rely on it.
//
// Removal test: remove one of the three clauses of the check at the top of
// refuseAgentToken, and its row gets the refusal.
func TestRefuseAgentTokenGuards(t *testing.T) {
	t.Parallel()

	acme := namespace.Name("acme")
	tests := []struct {
		name    string
		id      string
		obj     identity.Object
		refused bool
	}{
		{"a correct request", acmePoolID, identity.NamespaceObject(acme), true},
		{"a namespace name that is not valid", acmePoolID, identity.NamespaceObject("Not Valid!"), false},
		{"a pool ID that is not valid", "ws-1", identity.NamespaceObject(acme), false},
		{"an object that is not a namespace", acmePoolID, unitObjectOf(t, acme), false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			entries := newTestAudit()
			h := newAgentTokenHandler(
				t,
				runnerGrants{manage: map[namespace.Name]bool{acme: true}, read: nil},
				newStubPools(),
				entries,
			)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, agentPoolPath(tc.id), http.NoBody)
			req.SetPathValue("id", tc.id)

			rec := httptest.NewRecorder()
			var caller identity.Principal

			caller.Subject = "ada"

			tfe.RefuseAgentToken(h, rec, req, caller, tc.obj)

			wantStatus, wantCode := http.StatusInternalServerError, errcode.ServerInternal
			if tc.refused {
				wantStatus, wantCode = http.StatusForbidden, errcode.RunnerTFEAgentTokenRefused
			}

			if rec.Code != wantStatus || !strings.Contains(rec.Body.String(), wantCode) {
				t.Fatalf("answer = %d %s, want %d with the code %s", rec.Code, rec.Body.String(), wantStatus, wantCode)
			}

			if refusals := len(refusalEntries(entries)); (refusals == 1) != tc.refused || refusals > 1 {
				t.Fatalf("refusal entries = %d, want the entry only on the correct row", refusals)
			}

			checkNoStoredToken(t, entries)
		})
	}
}

// unitObjectOf returns a workspace object in the namespace ns: its namespace
// name is valid, and it is not a namespace object.
func unitObjectOf(t *testing.T, ns namespace.Name) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", ns, "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return obj
}

// signedInAt is the fixed sign-in time of the session of acceptingSessions.
func signedInAt() time.Time {
	return time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
}

// acceptingSessions takes every session cookie as the session of corp:alice,
// who signed in at signedInAt. A request that the route lets reach the
// session check would authenticate.
type acceptingSessions struct{}

func (acceptingSessions) Authenticate(context.Context, session.Secret, audit.Entry) (session.Match, error) {
	return session.Match{
		Session: session.Session{
			CreatedAt:    time.Time{},
			LastSeenAt:   time.Time{},
			AuthTime:     signedInAt(),
			EndedAt:      time.Time{},
			ID:           "ses-1",
			PrincipalID:  "prn-1",
			Provider:     "corp",
			EndReason:    "",
			SignInReason: "",
			SourceIP:     "",
			UserAgent:    "",
			Generation:   1,
		},
		Owner: session.Owner{
			ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "prn-1", Subject: "corp:alice", DisplayName: "Alice",
			Kind: principal.KindPerson, BreakGlass: false,
		},
		Digest:          session.Digest{},
		Policy:          session.DefaultPolicy(),
		Accounts:        session.AccountPolicy{Inactivity: 0, DisableAccounts: false},
		RequestRecorded: false, Generation: 1,
	}, nil
}

func (s acceptingSessions) AuthenticateSignOut(
	ctx context.Context, k session.Secret, e audit.Entry,
) (session.Match, error) {
	return s.Authenticate(ctx, k, e)
}

func (s acceptingSessions) AuthenticateAgain(ctx context.Context, k session.Secret) (session.Match, error) {
	var none audit.Entry

	return s.Authenticate(ctx, k, none)
}

// TestAgentTokenRouteTakesNoSessionCookie sends the agent token request with a
// valid session cookie and no Authorization header, to a handler whose session
// check accepts every cookie. The route is for tokens only: it answers 401,
// reads no pool and writes no refusal entry. A console session never reaches
// it, so the route needs no session context.
//
// Removal test: change the scope of the route to ScopeConsole and the request
// authenticates as the person of the session: the answer is no 401, and this
// test fails.
func TestAgentTokenRouteTakesNoSessionCookie(t *testing.T) {
	t.Parallel()

	checker, err := sessionauth.New(acceptingSessions{}, []string{"https://dustpan.example"})
	if err != nil {
		t.Fatalf("session check: %v", err)
	}

	secret, err := session.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}

	pools := newStubPools()
	entries := newTestAudit()
	h := newAgentTokenHandlerWith(
		t, runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}, pools, entries, checker,
	)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, agentPoolPath(acmePoolID), http.NoBody)
	req.AddCookie(&http.Cookie{
		Name: sessionauth.Cookie, Value: secret.Reveal(), Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (%s)", rec.Code, rec.Body.String())
	}

	if pools.readCount() != 0 || len(refusalEntries(entries)) != 0 {
		t.Fatalf("pool reads = %d, refusal entries = %d, want none", pools.readCount(), len(refusalEntries(entries)))
	}

	checkNoStoredToken(t, entries)
}
