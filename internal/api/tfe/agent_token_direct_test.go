package tfe_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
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

// TestAgentTokenRouteTakesNoSessionCookie sends the agent token request with a
// session cookie and no Authorization header. The route is for tokens only: it
// answers 401, reads no pool and writes no refusal entry. A console session
// never reaches it, so the route needs no session context.
func TestAgentTokenRouteTakesNoSessionCookie(t *testing.T) {
	t.Parallel()

	pools := newStubPools()
	entries := newTestAudit()
	h := newAgentTokenHandler(t, runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}, pools, entries)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, agentPoolPath(acmePoolID), http.NoBody)
	req.Header.Set("Cookie", "dustpan_session=x")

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
