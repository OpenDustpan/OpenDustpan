package pulumi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// openAuthorizer names the organization ns for each principal, as a hostile
// authorizer would. err, when set, is its refusal.
type openAuthorizer struct {
	identity.Authorizer

	ns  namespace.Name
	err error
}

func (openAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

func (a openAuthorizer) JobOrganization(context.Context, identity.Principal) (namespace.Name, string, error) {
	return a.ns, "", a.err
}

// TestJobStartupDecidesWithoutItsNeighbors proves that the decision refuses each
// bad input alone: the authorizer allows everything, and no route or router is
// before it.
func TestJobStartupDecidesWithoutItsNeighbors(t *testing.T) {
	t.Parallel()

	const user, defaultOrg = "/api/user", "/api/user/organizations/default"

	for _, tc := range []struct {
		name, method, path string
		ns                 namespace.Name
		token, credential  bool
		refusal            error
		allowed            bool
	}{
		{"the user", http.MethodGet, user, "acme", true, true, nil, true},
		{"the default organization", http.MethodGet, defaultOrg, "acme", true, true, nil, true},
		{"a refusal that names an organization", http.MethodGet, user, "acme", true, true, identity.ErrDenied, false},
		{"HEAD", http.MethodHead, user, "acme", true, true, nil, false},
		{"POST", http.MethodPost, user, "acme", true, true, nil, false},
		{"no organization", http.MethodGet, user, "", true, true, nil, false},
		{"no default organization", http.MethodGet, defaultOrg, "", true, true, nil, false},
		{"only the job ID", http.MethodGet, user, "acme", true, false, nil, false},
		{"only the credential", http.MethodGet, user, "acme", false, true, nil, false},
		{"no path", http.MethodGet, "", "acme", true, true, nil, false},
		{"a trailing slash", http.MethodGet, user + "/", "acme", true, true, nil, false},
		{"the stacks", http.MethodGet, user + "/stacks", "acme", true, true, nil, false},
		{"the organizations", http.MethodGet, user + "/organizations", "acme", true, true, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				h     Handler
				p     identity.Principal
				route Route
			)

			h.authz = openAuthorizer{Authorizer: nil, ns: tc.ns, err: tc.refusal}
			route.Path = tc.path

			if tc.token {
				p.JobID = "job-a"
			}

			if tc.credential {
				p.Credential = identity.CredentialJobToken
			}

			got, err := h.decideJobStartup(t.Context(), tc.method, p, route)
			if tc.allowed != (err == nil) || tc.allowed != (got.body != nil) {
				t.Fatalf("decision = %+v, %v, want allowed = %t", got, err, tc.allowed)
			}

			if !tc.allowed && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("error = %v, want a refusal", err)
			}
		})
	}
}
