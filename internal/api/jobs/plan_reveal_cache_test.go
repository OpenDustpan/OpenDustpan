package jobs_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/access/accesstest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	revealGroup  = "grp-readers"
	revealPerson = "prn-reader"
)

// groupAccess is the real authorizer on a store in which the caller gets each
// action through a group only.
type groupAccess struct {
	*access.Authorizer

	store *sqlite.Store
}

func newGroupAccess(t *testing.T, subject string) *groupAccess {
	t.Helper()

	at := time.Unix(0, 0)
	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { must(t, st.Close()) })

	var ns namespace.Namespace

	ns.ID, ns.Name, ns.CreatedAt, ns.FailoverVersion = namespace.NewID(), "acme", at, 1
	must(t, st.CreateNamespace(t.Context(), ns))

	var person principal.Principal

	person.ID, person.Subject, person.CreatedAt, person.UpdatedAt = revealPerson, subject, at, at
	person.Kind, person.Source = principal.KindPerson, principal.SourceLocal
	must(t, st.CreatePrincipal(t.Context(), person, storetest.ServerChange(at, "principal:"+revealPerson)))

	var group principal.Group

	group.ID, group.Name, group.CreatedAt, group.UpdatedAt = revealGroup, "readers", at, at
	group.Source = principal.SourceLocal
	must(t, st.CreateGroup(t.Context(), group, storetest.ServerChange(at, "group:"+revealGroup)))

	var member principal.Membership

	member.GroupID, member.PrincipalID, member.AddedAt = revealGroup, revealPerson, at
	member.Source, member.State = principal.MembershipSourceLocal, principal.MembershipStateActive
	must(t, st.AddMember(t.Context(), member, storetest.ServerChange(at, "group:"+revealGroup),
		func(context.Context, principal.GroupReads) error { return nil }, nil))

	var grant access.Grant

	grant.ID, grant.Role, grant.CreatedBy, grant.CreatedAt = accesstest.GrantID(
		"readers",
	), access.RoleAdmin, "admin", at
	grant.Object = identity.NamespaceObject("acme")
	grant.Subject = access.Subject{Kind: access.SubjectGroup, ID: revealGroup}
	fence, change := storetest.GrantWrite(t, st, grant.Object, at, "grant:readers")
	must(t, st.CreateGrant(t.Context(), grant, fence, change, nil))

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now: nil, Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatal(err)
	}

	return &groupAccess{Authorizer: authz, store: st}
}

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

// TestPlanRevealReadsTheGroupsAfterTheBody removes the caller from the group
// that holds the grant while the handler reads the body. The server keeps the
// groups of a caller for one request, and the second check must not use them.
func TestPlanRevealReadsTheGroupsAfterTheBody(t *testing.T) {
	t.Parallel()

	for _, removes := range []bool{false, true} {
		authz := newGroupAccess(t, "ada")
		r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.Authorizer = authz })

		req := httptest.NewRequestWithContext(
			access.WithRequestCache(t.Context()), http.MethodPost, revealURL, nil,
		)
		req.Header.Set("Authorization", "token "+testToken)
		req.Body = lateBody(func() {
			if removes {
				must(t, authz.store.RemoveMember(t.Context(), revealGroup, revealPerson,
					storetest.ServerChange(time.Unix(1, 0), "group:"+revealGroup)))
			}
		})

		want := http.StatusOK
		if removes {
			want = http.StatusNotFound
		}

		if rec, _ := sendReveal(t, r.h, req); rec.Code != want {
			t.Errorf("reveal, member removed %t = %d %s, want %d", removes, rec.Code, rec.Body.String(), want)
		}
	}
}
