package pulumi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errJobOrganization = errors.New("the job store failed")

// organizationAuthorizer allows every action, as a hostile authorizer would,
// and answers the organization of the job with ns, id and err.
type organizationAuthorizer struct {
	identity.Authorizer

	ns  namespace.Name
	id  string
	err error
}

func (a organizationAuthorizer) JobOrganization(
	context.Context, identity.Principal,
) (namespace.Name, string, error) {
	return a.ns, a.id, a.err
}

// markedAuthenticator resolves each token to a principal with the marks of a job
// token that the test sets.
type markedAuthenticator struct {
	job        string
	credential identity.Credential
}

func (a markedAuthenticator) AuthenticateToken(ctx context.Context, _ string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, "test-token")
	p.JobID, p.Credential = a.job, a.credential

	return p, err
}

func startupFixture(t *testing.T, authz identity.Authorizer, authn identity.Authenticator) updateFixture {
	t.Helper()

	return newUpdateFixtureWithAuthenticator(t, authz, authn, fixtureOptions{
		manual: nil, jobs: nil, checker: nil, limit: 0, cutoff: 0, replayer: nil,
		guard: newStateGuard(gate.ResultAllow, nil), placer: nil, placement: nil,
	})
}

// getAs sends GET path and returns the answer.
func (f updateFixture) getAs(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	req.Header.Set("Authorization", "token any")

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

// TestJobTokenReadsItsOrganization proves that GET /api/user tells a job token
// only its job and the organization that the authorizer names, and nothing about
// the starter, also when the authorizer allows every action. Each refusal writes
// one denied entry.
func TestJobTokenReadsItsOrganization(t *testing.T) {
	t.Parallel()

	const answer = `{"githubLogin":"job-a","name":"job-a","organizations":[{"githubLogin":"acme","name":"acme"}]}`

	reads := func(id string, err error) identity.Authorizer {
		return organizationAuthorizer{Authorizer: allowAll(), ns: "acme", id: id, err: err}
	}
	outside := fmt.Errorf("%w: %w", identity.ErrDenied, ipallow.ErrAddressNotAllowed)

	for _, tc := range []struct {
		name   string
		authz  identity.Authorizer
		status int
		header string
		body   string
	}{
		{"through a grant", reads("grt-1", nil), http.StatusOK, "grt-1", answer},
		{"through the namespace", reads("", nil), http.StatusOK, "", answer},
		{"refused", reads("", identity.ErrDenied), http.StatusForbidden, "", ""},
		{"address refused", reads("", outside), http.StatusForbidden, "", ""},
		{"store fault", reads("", errJobOrganization), http.StatusInternalServerError, "", ""},
		{"invalid grant ID", reads("grt-a\r\nX-A: 1", nil), http.StatusInternalServerError, "", ""},
		{"an authorizer that names no job", allowAll(), http.StatusForbidden, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := startupFixture(t, tc.authz, jobAuthenticator{})
			rec := f.getAs(t, "/api/user")

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}

			if got := rec.Header().Get(access.HeaderDiscoveryGrant); got != tc.header {
				t.Errorf("%s = %q, want %q", access.HeaderDiscoveryGrant, got, tc.header)
			}

			if got := strings.TrimSpace(rec.Body.String()); tc.body != "" && got != tc.body {
				t.Errorf("body = %s, want %s", got, tc.body)
			}

			want := 1
			if tc.status == http.StatusOK {
				want = 0
			}

			if got := deniedCount(f); got != want {
				t.Errorf("denied entries = %d, want %d", got, want)
			}
		})
	}
}

// TestPrincipalWithOneJobMarkGetsNoPersonAnswer proves that a principal with only
// one mark of a job token never reaches the answer of a person.
func TestPrincipalWithOneJobMarkGetsNoPersonAnswer(t *testing.T) {
	t.Parallel()

	for name, authn := range map[string]markedAuthenticator{
		"a job ID with an access token": {job: "job-a", credential: identity.CredentialAccessToken},
		"a job token with no job ID":    {job: "", credential: identity.CredentialJobToken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := startupFixture(t, allowAll(), authn)
			if rec := f.getAs(t, "/api/user"); rec.Code != http.StatusForbidden || deniedCount(f) != 1 {
				t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", rec.Code, deniedCount(f), rec.Body.String())
			}
		})
	}
}

// TestJobTokenReadsItsDefaultOrganization proves that a job token gets the
// organization of its job as the default organization. The starter can read
// each namespace of the server, and that never changes the answer.
func TestJobTokenReadsItsDefaultOrganization(t *testing.T) {
	t.Parallel()

	const path = "/api/user/organizations/default"

	for _, tc := range []struct {
		name   string
		authz  identity.Authorizer
		status int
		body   string
		denied int
	}{
		{
			"the organization of the job is not the one of the starter",
			organizationAuthorizer{Authorizer: allowAll(), ns: "of-the-job", id: "", err: nil},
			http.StatusOK, `{"GitHubLogin":"of-the-job","Messages":[]}`, 0,
		},
		{
			"refused",
			organizationAuthorizer{Authorizer: allowAll(), ns: "of-the-job", id: "", err: identity.ErrDenied},
			http.StatusForbidden, "", 1,
		},
		{"an authorizer that names no job", allowAll(), http.StatusForbidden, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := startupFixture(t, tc.authz, jobAuthenticator{})
			rec := f.getAs(t, path)

			if got := strings.TrimSpace(rec.Body.String()); rec.Code != tc.status || (tc.body != "" && got != tc.body) {
				t.Fatalf("answer = %d %s, want %d %s", rec.Code, got, tc.status, tc.body)
			}

			if got := deniedCount(f); got != tc.denied {
				t.Errorf("denied entries = %d, want %d", got, tc.denied)
			}
		})
	}
}
