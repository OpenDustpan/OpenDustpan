package tfe_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var errStartupRead = errors.New("startup read failed")

// jobAuthenticator resolves each token to a job token of job-1. The tokens
// only-job-id and only-credential have only one mark of a job token.
type jobAuthenticator struct{}

func (jobAuthenticator) AuthenticateToken(_ context.Context, raw string) (identity.Principal, error) {
	p := identity.Principal{
		Subject: "alice", DisplayName: "alice", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialJobToken, JobID: "job-1",
	}

	switch raw {
	case "only-job-id":
		p.Credential = identity.CredentialAccessToken
	case "only-credential":
		p.JobID = ""
	default:
		// Each other token has both marks.
	}

	return p, nil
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

			checkLimitItem(t, rec)

			if got := countDeniedEntries(entries); got != tc.denied {
				t.Errorf("%d denied entries, want %d", got, tc.denied)
			}
		})
	}
}

// checkLimitItem checks that only a 200 names the item of the limit of the job
// token.
func checkLimitItem(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	want := ""
	if rec.Code == http.StatusOK {
		want = identity.StartupReadEntitlements
	}

	if got := rec.Header().Get(identity.HeaderJobLimitItem); got != want {
		t.Errorf("%s = %q, want %q", identity.HeaderJobLimitItem, got, want)
	}
}

// TestOneJobMarkIsNoPerson reads each discovery route with a principal that has
// only one mark of a job token. The authorizer allows every action, so a handler
// that takes the caller for a person would answer.
func TestOneJobMarkIsNoPerson(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"only-job-id", "only-credential"} {
		for _, route := range []string{"entitlement-set", "workspaces"} {
			entries := newTestAudit()
			req := httptest.NewRequestWithContext(
				t.Context(), http.MethodGet, "/api/v2/organizations/acme/"+route, http.NoBody,
			)
			req.Header.Set("Authorization", "Bearer "+caller)

			rec := httptest.NewRecorder()
			jobDiscoveryHandler(t, allowAll(), entries).ServeHTTP(rec, req)

			if got := countDeniedEntries(entries); rec.Code != http.StatusNotFound || got != 1 {
				t.Errorf("%s reads %s: %d with %d denied entries, want 404 and 1", caller, route, rec.Code, got)
			}
		}
	}
}

// TestJobTokenListsNoFenceWriter lists state versions with one that a person wrote
// from an old fence. The list for a job token does not name the person.
func TestJobTokenListsNoFenceWriter(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	newListStateHandlerFor(t, jobAuthenticator{}).ServeHTTP(rec, stateRequest(t, listTarget("")))

	doc := decodeStateList(t, rec)

	for _, item := range doc.Data {
		if item.ID == "sv-2" && item.Attributes.FenceBy == "another-principal" {
			return
		}
	}

	t.Errorf("list = %+v, want sv-2 with fence-by another-principal", doc.Data)
}

// racedRestoreWorkspaces refuses a restore with err, as the domain does when the lock
// that refused it is gone at the second read.
type racedRestoreWorkspaces struct {
	stubWorkspaces

	err error
}

func (w racedRestoreWorkspaces) Restore(
	context.Context, workspace.ID, workspace.StateVersionID, string, audit.Entry,
) (workspace.StateVersion, error) {
	var none workspace.StateVersion

	return none, w.err
}

// TestJobTokenRestoreNamesNoHolder restores a version while a person takes and
// releases the lock. The refusal has no login, also when only the text of the error
// names the holder.
func TestJobTokenRestoreNamesNoHolder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{
			"the lock of the refusal", &workspace.LockRefusedError{
				Lock: workspace.Lock{
					LockedAt: time.Unix(1, 0), ID: "lock-1", Holder: "bob", Reason: "", TokenID: "", JobID: "",
				},
				Err: fmt.Errorf("%w by bob", workspace.ErrLocked),
			}, "held by another-principal",
		},
		{
			"the text only", fmt.Errorf("%w: held by bob", workspace.ErrLockedByOther),
			workspace.ErrLockedByOther.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			authz := allowAll()

			handler, err := tfe.NewHandler(tfe.Config{
				Registry: nil, Authenticator: jobAuthenticator{}, Authorizer: authz, AddressGate: nil,
				Logger: slog.New(slog.DiscardHandler), Namespaces: newTestNamespaces(t),
				Workspaces:    racedRestoreWorkspaces{stubWorkspaces: stubWorkspaces{}, err: tc.err},
				OutputChecker: newTestOutputChecker(t, authz, stubWorkspaces{}), BaseURL: baseurl.Resolver{},
				Audit: newTestAudit(), Gate: nil, MaxStateBytes: 0, OnAuditFailure: nil, DenialLimiter: nil,
				Sessions: nil, SessionPolicy: nil, StateGuard: stategate.Off("the test keeps no gates"),
				Placer: testPlacer(), Pools: nil,
			})
			if err != nil {
				t.Fatalf("handler: %v", err)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, restoreRequest(t, "sv-test123"))

			body := rec.Body.String()
			if rec.Code != http.StatusConflict || !strings.Contains(body, tc.want) || strings.Contains(body, "bob") {
				t.Errorf("restore = %d %s, want 409 with %q and no login", rec.Code, body, tc.want)
			}
		})
	}
}
