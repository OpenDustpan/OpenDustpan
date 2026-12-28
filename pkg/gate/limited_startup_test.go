package gate_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// startupReads is what a server asks its outermost authorizer about a job token.
type startupReads interface {
	AuthorizeStartupRead(ctx context.Context, p identity.Principal, ns namespace.Name) (string, error)
	JobOrganization(ctx context.Context, p identity.Principal) (namespace.Name, string, error)
}

// startupGrants is grants that also decides the start-up reads of a job token, for
// the organization acme. refuse is its error.
type startupGrants struct {
	grants

	refuse error
}

func (g startupGrants) AuthorizeStartupRead(context.Context, identity.Principal, namespace.Name) (string, error) {
	return "grt-1", g.refuse
}

func (g startupGrants) JobOrganization(context.Context, identity.Principal) (namespace.Name, string, error) {
	return "acme", "grt-1", g.refuse
}

// startupErrors holds the error of each start-up read.
type startupErrors struct{ read, org error }

// startupAnswers asks auth for both start-up reads of ci and returns their errors.
func startupAnswers(t *testing.T, auth identity.Authorizer) startupErrors {
	t.Helper()

	reads, ok := auth.(startupReads)
	if !ok {
		t.Fatal("LimitedAuthorizer hides the start-up reads of a job token")
	}

	p := principal("ci", false)
	id, readErr := reads.AuthorizeStartupRead(t.Context(), p, "acme")
	ns, orgID, orgErr := reads.JobOrganization(t.Context(), p)

	if allowed := readErr == nil; allowed != (id == "grt-1") {
		t.Fatalf("start-up read = %q, %v, want the grant only with a success", id, readErr)
	}

	if allowed := orgErr == nil; allowed != (ns == "acme" && orgID == "grt-1") {
		t.Fatalf("organization = %q %q, %v, want both only with a success", ns, orgID, orgErr)
	}

	return startupErrors{read: readErr, org: orgErr}
}

// TestLimitedStartupReads proves that a start-up read of a job token meets the rule
// of job tokens and the access limits, and that the stricter answer wins.
func TestLimitedStartupReads(t *testing.T) {
	t.Parallel()

	const (
		namespaceRead = `forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`
		callerRead    = `forbid (principal, action == OpenDustpan::Action::"caller:read", resource);`
	)

	jobRule := startupGrants{allow: nil, refuse: nil}
	refused := startupGrants{allow: nil, refuse: identity.ErrDenied}

	for _, tc := range []struct {
		name     string
		inner    identity.Authorizer
		scope    gate.Scope
		limit    string
		wantRead error
		wantOrg  error
	}{
		{"both allow", jobRule, gate.InstallationScope(), "", nil, nil},
		{"the job rule refuses", refused, gate.InstallationScope(), "", identity.ErrDenied, identity.ErrDenied},
		{"a limit on the organization", jobRule, gate.NamespaceScope("acme"), namespaceRead, gate.ErrLimited, gate.ErrLimited},
		{"a limit on the read of the caller", jobRule, gate.InstallationScope(), callerRead, nil, gate.ErrLimited},
		{
			"no job rule",
			grants{allow: map[string]bool{"ci": true}},
			gate.InstallationScope(), "",
			identity.ErrDenied, identity.ErrDenied,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			if tc.limit != "" {
				e.putScopeLimit(t, tc.scope, tc.limit)
			}

			got := startupAnswers(t, gate.LimitedAuthorizer(tc.inner, e.svc))
			readErr, orgErr := got.read, got.org

			if !errors.Is(readErr, tc.wantRead) || !errors.Is(orgErr, tc.wantOrg) {
				t.Fatalf(
					"start-up read = %v, organization = %v, want %v and %v",
					readErr,
					orgErr,
					tc.wantRead,
					tc.wantOrg,
				)
			}

			if readErr != nil && !errors.Is(readErr, identity.ErrDenied) ||
				orgErr != nil && !errors.Is(orgErr, identity.ErrDenied) {
				t.Fatalf("start-up read = %v, organization = %v, want denials", readErr, orgErr)
			}
		})
	}
}
