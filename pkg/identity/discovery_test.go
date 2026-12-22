package identity_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errGrantStore = errors.New("the grant store failed")

// starterAuthorizer is the authorizer behind the rule. It gives the starter the
// actions of allowed, on any object, and names grantID as the discovery grant.
type starterAuthorizer struct {
	allowed  []identity.Action
	grantID  string
	grantErr error
	authErr  error
	seen     *[]identity.Principal
}

func (a starterAuthorizer) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.seen != nil {
		*a.seen = append(*a.seen, p)
	}

	if a.authErr != nil {
		return a.authErr
	}

	for _, allowed := range a.allowed {
		if allowed == action {
			return nil
		}
	}

	return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

func (starterAuthorizer) ListObjects(
	context.Context, identity.Principal, identity.Action,
) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

func (a starterAuthorizer) DiscoveryGrantID(
	_ context.Context, p identity.Principal, _ namespace.Name,
) (string, error) {
	if a.seen != nil {
		*a.seen = append(*a.seen, p)
	}

	return a.grantID, a.grantErr
}

// startupCase is one row of TestJobTokenStartupRead.
type startupCase struct {
	name   string
	p      identity.Principal
	ns     namespace.Name
	next   starterAuthorizer
	units  *fakeJobUnits
	wantID string
	want   error
}

// TestJobTokenStartupRead sends the start-up read directly to the rule. Only a
// token of a live job reads its own organization, and only when the starter can.
func TestJobTokenStartupRead(t *testing.T) {
	t.Parallel()

	const grantID = "grt-1"

	units := func(err error) *fakeJobUnits {
		unit := unitOfJob(t, jobUnitObject(t, "acme", "web/prod", "unt-1"))

		return &fakeJobUnits{units: map[string]identity.JobUnit{"job-1": unit}, err: err, reads: nil}
	}
	named := starterAuthorizer{allowed: nil, grantID: grantID, grantErr: nil, authErr: nil, seen: nil}
	reader := starterAuthorizer{
		allowed: []identity.Action{identity.ActionNamespaceRead}, grantID: "", grantErr: nil, authErr: nil, seen: nil,
	}
	nothing := starterAuthorizer{allowed: nil, grantID: "", grantErr: nil, authErr: nil, seen: nil}
	grantFault := starterAuthorizer{allowed: nil, grantID: "", grantErr: errGrantStore, authErr: nil, seen: nil}
	authFault := starterAuthorizer{allowed: nil, grantID: grantID, grantErr: nil, authErr: errGrantStore, seen: nil}

	unknown := jobToken()
	unknown.JobID = "job-2"

	noJob := jobToken()
	noJob.JobID = ""

	person := withCredential(jobToken(), identity.CredentialAccessToken)
	person.JobID = ""

	mixed := withCredential(jobToken(), identity.CredentialAccessToken)

	for _, tc := range []startupCase{
		{"a grant in the namespace is named", jobToken(), "acme", named, units(nil), grantID, nil},
		{"the starter reads the namespace", jobToken(), "acme", reader, units(nil), "", nil},
		{"another organization", jobToken(), "other", named, units(nil), "", identity.ErrJobTokenOtherUnit},
		{"another organization that the starter reads", jobToken(), "other", reader, units(nil), "", identity.ErrJobTokenOtherUnit},
		{"no organization", jobToken(), "", reader, units(nil), "", identity.ErrDenied},
		{"the starter lost the grants", jobToken(), "acme", nothing, units(nil), "", identity.ErrDenied},
		{"an unknown or ended job", unknown, "acme", reader, units(nil), "", identity.ErrDenied},
		{"a token with no job", noJob, "acme", reader, units(nil), "", identity.ErrDenied},
		{"a job ID with another credential", mixed, "acme", reader, units(nil), "", identity.ErrDenied},
		{"a person", person, "acme", reader, units(nil), "", identity.ErrDenied},
		{"the job store failed", jobToken(), "acme", reader, units(errGrantStore), "", errGrantStore},
		{"the grant read failed", jobToken(), "acme", grantFault, units(nil), "", errGrantStore},
		{"the authorizer failed", jobToken(), "acme", authFault, units(nil), "", errGrantStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rule := identity.JobTokenRule{Next: tc.next, Units: tc.units, UnitIDs: nil}

			id, err := rule.AuthorizeStartupRead(t.Context(), tc.p, tc.ns)
			if !errors.Is(err, tc.want) || id != tc.wantID {
				t.Fatalf("AuthorizeStartupRead = %q, %v; want %q, %v", id, err, tc.wantID, tc.want)
			}

			if isFault := errors.Is(tc.want, errGrantStore); err != nil && errors.Is(err, identity.ErrDenied) == isFault {
				t.Fatalf("AuthorizeStartupRead = %v, want a denial only for a refusal", err)
			}

			// JobOrganization takes no name, so it decides each case but the ones
			// that name another organization in the same way.
			if tc.ns != "acme" {
				return
			}

			ns, id, err := rule.JobOrganization(t.Context(), tc.p)
			if !errors.Is(err, tc.want) || id != tc.wantID || (ns == "acme") != (tc.want == nil) || (err != nil && ns != "") {
				t.Fatalf("JobOrganization = %q, %q, %v; want acme only without an error, %q, %v", ns, id, err, tc.wantID, tc.want)
			}
		})
	}
}

// TestJobTokenStartupReadClearsElevation proves that the authorizer behind the
// rule decides for the starter without an administrator mark.
func TestJobTokenStartupReadClearsElevation(t *testing.T) {
	t.Parallel()

	var seen []identity.Principal

	unit := unitOfJob(t, jobUnitObject(t, "acme", "web/prod", "unt-1"))
	rule := identity.JobTokenRule{
		Next:    starterAuthorizer{allowed: nil, grantID: "grt-1", grantErr: nil, authErr: nil, seen: &seen},
		Units:   &fakeJobUnits{units: map[string]identity.JobUnit{"job-1": unit}, err: nil, reads: nil},
		UnitIDs: nil,
	}

	p := jobToken()
	p.Admin, p.TemporaryAdministrator = true, true

	if _, err := rule.AuthorizeStartupRead(t.Context(), p, "acme"); err != nil {
		t.Fatalf("AuthorizeStartupRead: %v", err)
	}

	if len(seen) == 0 {
		t.Fatal("the authorizer behind the rule was not asked")
	}

	for _, got := range seen {
		if got.Admin || got.TemporaryAdministrator {
			t.Errorf("the authorizer behind the rule saw %+v, want no administrator mark", got)
		}
	}
}

// TestJobTokenStartupReadWithoutNamedGrants proves the read over an authorizer
// that names no grants: the starter then needs the read of the unit of the job.
func TestJobTokenStartupReadWithoutNamedGrants(t *testing.T) {
	t.Parallel()

	unit := unitOfJob(t, jobUnitObject(t, "acme", "web/prod", "unt-1"))

	for _, tc := range []struct {
		name    string
		allowed []identity.Action
		want    error
	}{
		{"the starter reads the unit", []identity.Action{identity.ActionUnitRead}, nil},
		{"the starter reads nothing", nil, identity.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			next := starterAuthorizer{
				allowed: tc.allowed, grantID: "", grantErr: identity.ErrGrantsNotNamed, authErr: nil, seen: nil,
			}
			rule := identity.JobTokenRule{
				Next:    next,
				Units:   &fakeJobUnits{units: map[string]identity.JobUnit{"job-1": unit}, err: nil, reads: nil},
				UnitIDs: nil,
			}

			if id, err := rule.AuthorizeStartupRead(t.Context(), jobToken(), "acme"); id != "" || !errors.Is(err, tc.want) {
				t.Fatalf("AuthorizeStartupRead = %q, %v; want no ID, %v", id, err, tc.want)
			}
		})
	}
}

// TestDiscoveryGrantThroughTheRules proves that each rule passes the question
// on for a person, and that a job token and a reserved subject get no grant.
func TestDiscoveryGrantThroughTheRules(t *testing.T) {
	t.Parallel()

	next := starterAuthorizer{allowed: nil, grantID: "grt-1", grantErr: nil, authErr: nil, seen: nil}
	chain := identity.JobTokenRule{
		Next: identity.NamespaceServiceRule{Next: identity.SelfAllowed{Next: next, Actions: nil}}, Units: nil, UnitIDs: nil,
	}

	person := withCredential(jobToken(), identity.CredentialAccessToken)
	person.JobID = ""

	reserved := person
	reserved.Subject = identity.NamespaceServiceSubject("acme")

	for _, tc := range []struct {
		name string
		p    identity.Principal
		want string
	}{
		{"a person", person, "grt-1"},
		{"a job token", jobToken(), ""},
		{"a job ID with another credential", withCredential(jobToken(), identity.CredentialAccessToken), ""},
		{"a reserved subject", reserved, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			id, err := identity.DiscoveryGrantOf(t.Context(), chain, tc.p, "acme")
			if err != nil || id != tc.want {
				t.Fatalf("DiscoveryGrantOf = %q, %v; want %q", id, err, tc.want)
			}
		})
	}

	unnamed := identity.SelfAllowed{Next: identity.AdminOnly{}, Actions: nil}
	if _, err := identity.DiscoveryGrantOf(t.Context(), unnamed, person, "acme"); !errors.Is(err, identity.ErrGrantsNotNamed) {
		t.Fatalf("DiscoveryGrantOf over an authorizer with no names = %v, want ErrGrantsNotNamed", err)
	}
}
