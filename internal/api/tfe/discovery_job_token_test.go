package tfe_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errStartupRead = errors.New("startup read failed")

// jobAuthenticator resolves each token to a job token of job-1.
type jobAuthenticator struct{}

func (jobAuthenticator) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	return identity.Principal{
		Subject: "alice", DisplayName: "alice", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialJobToken, JobID: "job-1",
	}, nil
}

// startupAuthorizer allows every action, as a hostile authorizer would, and
// answers the start-up read with id and err.
type startupAuthorizer struct {
	identity.Authorizer

	id  string
	err error
}

func (a startupAuthorizer) AuthorizeStartupRead(
	context.Context, identity.Principal, namespace.Name,
) (string, error) {
	return a.id, a.err
}

func jobDiscoveryHandler(t *testing.T, authz identity.Authorizer, entries *testAudit) *tfe.Handler {
	t.Helper()

	handler, err := tfe.NewHandler(tfe.Config{
		Registry: nil, Authenticator: jobAuthenticator{}, Authorizer: authz, AddressGate: nil,
		Logger: slog.New(slog.DiscardHandler), Namespaces: newTestNamespaces(t), Workspaces: stubWorkspaces{},
		OutputChecker: newTestOutputChecker(t, authz, stubWorkspaces{}), BaseURL: baseurl.Resolver{},
		Audit: entries, Gate: nil, MaxStateBytes: 0, OnAuditFailure: nil, DenialLimiter: nil, Sessions: nil,
		SessionPolicy: nil, StateGuard: stategate.Off("the test keeps no gates"), Placer: testPlacer(), Pools: nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// TestJobTokenDiscovery proves that a job token gets the entitlement set only
// from the start-up decision, and no other discovery route, also when the
// authorizer allows every action.
func TestJobTokenDiscovery(t *testing.T) {
	t.Parallel()

	const (
		entitlements = "/api/v2/organizations/acme/entitlement-set"
		workspaces   = "/api/v2/organizations/acme/workspaces"
	)

	allowed := func(id string, err error) identity.Authorizer {
		return startupAuthorizer{Authorizer: allowAll(), id: id, err: err}
	}
	outside := fmt.Errorf("%w: %w", identity.ErrDenied, ipallow.ErrAddressNotAllowed)
	denied := &identity.DeniedError{
		Subject: "alice", Action: identity.ActionNamespaceRead, Object: identity.NamespaceObject("acme"),
	}

	for _, tc := range []struct {
		name   string
		target string
		authz  identity.Authorizer
		status int
		header string
		denied int
	}{
		{"entitlements through a grant", entitlements, allowed("grt-1", nil), http.StatusOK, "grt-1", 0},
		{"entitlements through the namespace", entitlements, allowed("", nil), http.StatusOK, "", 0},
		{"entitlements refused", entitlements, allowed("", denied), http.StatusNotFound, "", 1},
		{"address refused", entitlements, allowed("", outside), http.StatusForbidden, "", 1},
		{"store fault", entitlements, allowed("", errStartupRead), http.StatusInternalServerError, "", 1},
		{"invalid grant ID", entitlements, allowed("grt-a\r\nX-A: 1", nil), http.StatusInternalServerError, "", 1},
		{"an authorizer with no start-up decision", entitlements, allowAll(), http.StatusNotFound, "", 1},
		{"workspace list", workspaces, allowed("grt-1", nil), http.StatusNotFound, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			entries := newTestAudit()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, http.NoBody)
			req.Header.Set("Authorization", "Bearer job")

			rec := httptest.NewRecorder()
			jobDiscoveryHandler(t, tc.authz, entries).ServeHTTP(rec, req)

			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}

			if got := rec.Header().Get(access.HeaderDiscoveryGrant); got != tc.header {
				t.Errorf("%s = %q, want %q", access.HeaderDiscoveryGrant, got, tc.header)
			}

			if got := countDeniedEntries(entries); got != tc.denied {
				t.Errorf("%d denied entries, want %d", got, tc.denied)
			}
		})
	}
}
