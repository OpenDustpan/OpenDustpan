package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestSignInProviderKeepsTheLastAdministrator disables the provider of the one
// site administrator that can sign in, while the password sign-in is on, so
// only the rule of the last administrator refuses it. The answer is a 409 that
// names the next step, with a denied entry, and the provider stays.
func TestSignInProviderKeepsTheLastAdministrator(t *testing.T) {
	t.Parallel()

	const code = "access.last-site-administrator"

	e := newLockoutEnv(t, "beta")
	subject, sess := e.signInSession(t, e.beta, "beta")

	p, err := e.store.GetPrincipalBySubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("read the person: %v", err)
	}

	at := e.clock.Now()
	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-last",
		Role: access.RoleSiteAdministrator, CreatedBy: "test",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	if err := e.store.CreateGrant(t.Context(), grant, fence, storetest.ServerChange(at, "@server"), nil); err != nil {
		t.Fatalf("create the grant: %v", err)
	}

	rec := e.sendWithSession(
		t, http.MethodPatch, sess, "/api/server/sign-in-providers/beta", `{"version":1,"enabled":false}`,
	)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+code+`"`) ||
		!strings.Contains(rec.Body.String(), "break-glass account with a passkey") {
		t.Fatalf("disable = %d %s, want 409 with %s and the next step", rec.Code, rec.Body.String(), code)
	}

	wantDenied(t, e.store, code)

	if !e.betaEnabled(t) {
		t.Fatal("the refused change disabled beta")
	}
}
