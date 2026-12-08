package dustpan_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress/plainconn"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// groupClaimGroups are the groups of the directory of TestSignInAppliesGroupClaims.
// Each name is also the group claim of alice and the name of a stored group.
const (
	claimOpenGroup      = "open-team"
	claimClosedGroup    = "closed-team"
	claimProtectedGroup = "operators"
)

// TestSignInAppliesGroupClaims signs alice in through the route of the server
// with an LDAP provider that reads memberOf. The directory puts alice in three
// groups, and each has a mapping. The server adds the membership of the open
// group. It refuses the add to the group that a person closed to the identity
// provider, and the add to the group that holds a sensitive action on the
// installation and does not trust the identity provider.
func TestSignInAppliesGroupClaims(t *testing.T) {
	t.Parallel()

	dir := ldaptest.Start(t)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapAliceUUID}}, UserName: "alice", Password: ldapAlicePassword,
	})

	for _, name := range []string{claimOpenGroup, claimClosedGroup, claimProtectedGroup} {
		dir.AddGroup(ldaptest.Group{Name: name, Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkMemberOf})
	}

	provider := ldapProvider()
	provider.ID, provider.URL, provider.RootCAs = "tls-ldap", dir.LDAPSURL(), dir.CertPool()
	provider.BindDN, provider.BaseDN = ldaptest.ServiceDN, ldaptest.BaseDN
	provider.BindPassword = session.NewPassword(dir.ServicePassword())
	provider.EmailAttribute, provider.NameAttribute = "", ""
	provider.Groups, provider.GroupBaseDN = "memberOf", ldaptest.GroupsDN
	provider.GroupMemberOfAttribute, provider.GroupNameAttribute = "memberOf", "cn"

	st := openAuditStore(t)
	groups := seedClaimGroups(t, st)

	opts := append(auditSinkServerOptions(t, st),
		dustpan.WithSettings(st.SettingStore(), plainconn.SettingDeclarations(), nil),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithLDAPLoopbackForTests(),
		dustpan.WithLDAPProvider(provider))

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if startErr := srv.Start(t.Context()); startErr != nil {
		t.Fatalf("Start: %v", startErr)
	}

	body, err := json.Marshal(map[string]string{"userName": "alice", "password": ldapAlicePassword})
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/dustpan/v1/sign-in/providers/tls-ldap/password", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("sign-in = %d %s, want %d", rec.Code, rec.Body.String(), http.StatusNoContent)
	}

	person, err := st.GetPrincipalBySubject(t.Context(), session.SubjectPrefix("tls-ldap")+ldapAliceUUID)
	if err != nil {
		t.Fatalf("read alice: %v", err)
	}

	member, _, err := st.ListGroupsOf(
		t.Context(),
		person.ID,
		principal.Query{After: "", Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false},
	)
	if err != nil {
		t.Fatalf("list the groups of alice: %v", err)
	}

	got := make([]string, 0, len(member))
	for _, g := range member {
		got = append(got, g.Name)
	}

	if len(got) != 1 || got[0] != claimOpenGroup {
		t.Fatalf("groups of alice = %v, want only %q (closed group %s and protected group %s refused)",
			got, claimOpenGroup, groups[claimClosedGroup], groups[claimProtectedGroup])
	}

	assertClaimAudit(t, st, groups)
}

// assertClaimAudit checks that the installation scope holds one add entry for
// the open group and one refusal entry for each of the other two groups.
func assertClaimAudit(t *testing.T, st *sqlite.Store, groups map[string]string) {
	t.Helper()

	refused, added := claimEntries(t, st)

	wantReason := map[string]string{
		claimClosedGroup:    "the group is closed to the identity provider",
		claimProtectedGroup: "the group is protected",
	}

	for _, name := range []string{claimClosedGroup, claimProtectedGroup} {
		got := refused["group:"+groups[name]]
		if len(got) != 1 || got[0] != wantReason[name] {
			t.Errorf("refusal reasons of group %s = %q, want [%q]", name, got, wantReason[name])
		}
	}

	if len(added) != 1 || added["group:"+groups[claimOpenGroup]] != 1 {
		t.Errorf("add entries = %v, want one for group %s", added, claimOpenGroup)
	}
}

// claimEntries reads the installation scope. It returns the reasons of the
// refusal entries by object, and the count of the add entries by object.
func claimEntries(t *testing.T, st *sqlite.Store) (map[string][]string, map[string]int) {
	t.Helper()

	list, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation scope: %v", err)
	}

	refused := map[string][]string{}
	added := map[string]int{}

	for i := range list.Entries {
		switch e := &list.Entries[i]; e.Action {
		case principal.AuditActionClaimRefuse:
			refused[e.Object] = append(refused[e.Object], reasonOf(e))
		case principal.AuditActionClaimAdd:
			added[e.Object]++
		default:
		}
	}

	return refused, added
}

// reasonOf returns the reason change of an audit entry, or an empty string.
func reasonOf(e *audit.Entry) string {
	for _, c := range e.Changes {
		if c.Key == "reason" {
			return c.New
		}
	}

	return ""
}

// seedClaimGroups stores the three groups, a mapping of each to its name for
// the provider tls-ldap, the close of the closed group and a grant of an
// operator role on the installation to the protected group. It returns the
// group IDs by name.
func seedClaimGroups(t *testing.T, st *sqlite.Store) map[string]string {
	t.Helper()

	at := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)
	ids := make(map[string]string, 3)

	for _, name := range []string{claimOpenGroup, claimClosedGroup, claimProtectedGroup} {
		g := principal.Group{
			CreatedAt: at, UpdatedAt: at, ID: "grp-" + strings.ReplaceAll(name, "-", ""), Name: name,
			Description: "", Source: principal.SourceLocal, MemberCount: 0,
			ClosedToIdentityProvider: name == claimClosedGroup,
		}

		if err := st.CreateGroup(t.Context(), g, storetest.ServerChange(at, "group:"+g.ID)); err != nil {
			t.Fatalf("create group %s: %v", name, err)
		}

		mapping := principal.GroupMapping{
			CreatedAt: at, Source: principal.MembershipSourceClaim, SourceID: "tls-ldap", ClaimValue: name,
			GroupID: g.ID, CreatedBy: "admin",
		}

		change := storetest.ServerChange(at, "group-mapping:"+g.ID)
		if err := st.PutGroupMapping(t.Context(), mapping, change); err != nil {
			t.Fatalf("map %s: %v", name, err)
		}

		ids[name] = g.ID
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-claim-operators",
		Role: access.RoleInstallationOperator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: ids[claimProtectedGroup]},
	}

	fence, entry := storetest.GrantWrite(t, st, identity.ServerObject(), at, "grant:"+grant.ID)
	if err := st.CreateGrant(t.Context(), grant, fence, entry, nil); err != nil {
		t.Fatalf("grant the operator role to the protected group: %v", err)
	}

	return ids
}
