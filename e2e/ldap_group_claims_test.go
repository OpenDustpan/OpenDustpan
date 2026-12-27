//go:build e2e

package e2e_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/pkg/access"
)

// Groups of the directory in the group claim steps. Each name is also the
// name of a stored group with a mapping at the TLS provider.
const (
	claimOpen      = "open-team"
	claimClosed    = "closed-team"
	claimProtected = "operators"
	claimWriters   = "writers"
	claimReaders   = "readers"
)

// TestLDAPGroupClaims signs a person in through an LDAP provider that reads
// memberOf, on each store. The directory puts the person in five groups and
// each has a mapping. The sign-in adds the memberships of the open group and
// of the group that only reads each namespace. It refuses the group that a
// person closed to the identity provider, the group that holds a sensitive
// action on the installation and the group that writes in each namespace. It
// writes one audit entry for each refusal.
func TestLDAPGroupClaims(t *testing.T) {
	t.Parallel()

	if e2e.UseBinaryServer() {
		t.Skip("the LDAP steps run against the in-process server: the binary refuses a directory on the loopback")
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	versions := e2e.Pulumi().Versions()
	if len(versions) == 0 {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), versions[0])
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, versions[0], err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runLDAPGroupClaimsOnStore(t, cli, db)
		})
	}
}

// runLDAPGroupClaimsOnStore runs the group claim steps on store.
func runLDAPGroupClaimsOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()

	dir := ldaptest.Start(t)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapE2EUUID}}, UserName: "alice", Password: ldapE2EPassword,
	})

	for _, name := range []string{claimOpen, claimClosed, claimProtected, claimWriters, claimReaders} {
		dir.AddGroup(ldaptest.Group{Name: name, Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkMemberOf})
	}

	env := e2e.NewEnvWithLDAPGroups(ctx, t, cli, store, dir)
	checkReady(ctx, t, env)

	ids := env.SeedClaimGroups(ctx, t, e2e.LDAPTLSProvider, []e2e.ClaimGroup{
		{Name: claimOpen, Closed: false, Role: ""},
		{Name: claimClosed, Closed: true, Role: ""},
		{Name: claimProtected, Closed: false, Role: access.RoleInstallationOperator},
		{Name: claimWriters, Closed: false, Role: access.RoleWriter},
		{Name: claimReaders, Closed: false, Role: access.RoleViewer},
	})

	c := ldapClient{env: env, browser: env.BrowserClient(t)}
	c.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
	c.checkSession(ctx, t)

	got := env.GroupNamesOfSubject(ctx, t, e2e.LDAPTLSProvider+":"+ldapE2EUUID)
	slices.Sort(got)

	if !slices.Equal(got, []string{claimOpen, claimReaders}) {
		t.Fatalf("groups of alice = %v, want only %q and %q", got, claimOpen, claimReaders)
	}

	env.PrepareFreshAdmin(ctx, t)
	checkClaimAudit(ctx, t, env, ids)
	checkGroupTrust(ctx, t, env, dirGroups{ids: ids, client: c})
	checkFilledGroupKeepsMembers(ctx, t, env, dirGroups{ids: ids, client: c})
	checkSuspendedMemberComesBack(ctx, t, env, dirGroups{ids: ids, client: c}, dir)
	checkProtectingGrant(ctx, t, env, dirGroups{ids: ids, client: c})
}

// groupMember is one member of a group in the API.
type groupMember struct {
	Principal e2ePrincipal `json:"principal"`
}

// memberList is a page of the members of a group in the API.
type memberList struct {
	Members []groupMember `json:"members"`
}

// checkSuspendedMemberComesBack removes the open group, which is protected
// now, from the directory. The next sign-in suspends the membership. An add
// alone answers 409. A remove and then an add give the membership back, as the
// guide says, and a later sign-in without the claim keeps it.
func checkSuspendedMemberComesBack(
	ctx context.Context, t *testing.T, env *e2e.Env, g dirGroups, dir *ldaptest.Server,
) {
	t.Helper()

	dir.RemoveGroup(claimOpen)
	g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
	checkSuspendEntries(ctx, t, env, g.ids[claimOpen], 1)

	members := "/api/server/groups/" + g.ids[claimOpen] + "/members"

	// The list shows the suspended member like each other member.
	var list memberList

	principalCallWithToken(ctx, t, env, principalStep{http.MethodGet, members, "", http.StatusOK}, &list)

	if len(list.Members) != 1 {
		t.Fatalf("members of %s = %+v, want the suspended member", claimOpen, list.Members)
	}

	alice := list.Members[0].Principal
	body := `{"principalID":"` + alice.ID + `"}`

	principalCallWithToken(ctx, t, env, principalStep{http.MethodPost, members, body, http.StatusConflict}, nil)
	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodDelete, members + "/" + alice.ID, "", http.StatusNoContent,
	}, nil)
	principalCallWithToken(ctx, t, env, principalStep{http.MethodPost, members, body, http.StatusCreated}, nil)

	g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
	checkSuspendEntries(ctx, t, env, g.ids[claimOpen], 1)

	if got := env.GroupNamesOfSubject(ctx, t, e2e.LDAPTLSProvider+":"+ldapE2EUUID); !slices.Contains(got, claimOpen) {
		t.Fatalf("groups of alice = %v, want %q too: a claim does not end a membership that a person added",
			got, claimOpen)
	}
}

// checkSuspendEntries fails unless the log of the installation holds want
// suspend entries for the group.
func checkSuspendEntries(ctx context.Context, t *testing.T, env *e2e.Env, group string, want int) {
	t.Helper()

	entries, err := fetchAuditEntries(ctx, env, "@server")
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	got := 0

	for i := range entries {
		if entries[i].Action == "group-claim:suspend-member" && entries[i].Object == "group:"+group {
			got++
		}
	}

	if got != want {
		t.Fatalf("suspend entries of group %s = %d, want %d", group, got, want)
	}
}

// checkFilledGroupKeepsMembers gives a data role on the installation to the
// open group, which the directory already filled. The group becomes protected
// and names the grant. The decision says that the identity provider gets no
// trust. The member stays, also after the next sign-in.
func checkFilledGroupKeepsMembers(ctx context.Context, t *testing.T, env *e2e.Env, g dirGroups) {
	t.Helper()

	var grant e2eGrant

	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodPost,
		"/api/server/grants",
		`{"subject":"group:` + g.ids[claimOpen] + `#member","role":"` + access.RoleWriter + `","trustIdentityProvider":false}`,
		http.StatusCreated,
	}, &grant)

	var group e2eGroup

	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodGet, "/api/server/groups/" + g.ids[claimOpen], "", http.StatusOK,
	}, &group)

	if !groupProtected(t, group) || group.ProtectedBy == nil || group.ProtectedBy.GrantID != grant.ID {
		t.Fatalf("group with %s on the installation = protected %t by %+v, want the grant %s",
			access.RoleWriter, groupProtected(t, group), group.ProtectedBy, grant.ID)
	}

	g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)

	if got := env.GroupNamesOfSubject(ctx, t, e2e.LDAPTLSProvider+":"+ldapE2EUUID); !slices.Contains(got, claimOpen) {
		t.Fatalf("groups of alice = %v, want %q too: the change of the group removes nobody", got, claimOpen)
	}
}

// dirGroups holds the stored groups of the claims and the browser of alice.
type dirGroups struct {
	ids    map[string]string
	client ldapClient
}

// groupTrust is the trust of a group in the API.
type groupTrust struct {
	SetBy string `json:"setBy"`
	SetAt string `json:"setAt"`
}

// trustedGroup is a group with its trust in the API.
type trustedGroup struct {
	Trust *groupTrust `json:"identityProviderTrust"`
}

// checkGroupTrust marks the protected group and the closed group as trusted
// from the identity provider with the access token of a site administrator. The
// next sign-in adds the membership of the protected group. The closed group
// stays closed.
func checkGroupTrust(ctx context.Context, t *testing.T, env *e2e.Env, g dirGroups) {
	t.Helper()

	trust := "/api/server/groups/" + g.ids[claimProtected] + "/trust"
	closed := "/api/server/groups/" + g.ids[claimClosed] + "/trust"

	principalCallWithToken(ctx, t, env, principalStep{http.MethodPut, trust, `{}`, http.StatusBadRequest}, nil)
	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodPut, "/api/server/groups/grp-unknown/trust", "", http.StatusNotFound,
	}, nil)
	principalCallWithToken(ctx, t, env, principalStep{http.MethodPut, trust, "", http.StatusNoContent}, nil)
	principalCallWithToken(ctx, t, env, principalStep{http.MethodPut, closed, "", http.StatusNoContent}, nil)

	var group trustedGroup

	read := principalStep{http.MethodGet, "/api/server/groups/" + g.ids[claimProtected], "", http.StatusOK}
	principalCallWithToken(ctx, t, env, read, &group)

	if group.Trust == nil || group.Trust.SetBy != "admin" || group.Trust.SetAt == "" {
		t.Fatalf("trust of the group = %+v, want the setter admin and the time", group.Trust)
	}

	g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)

	wantGroupsOfAlice(ctx, t, env, claimOpen, claimProtected, claimReaders)
	principalCallWithToken(ctx, t, env, principalStep{http.MethodDelete, trust, "", http.StatusNoContent}, nil)

	group.Trust = nil
	principalCallWithToken(ctx, t, env, read, &group)

	if group.Trust != nil {
		t.Fatalf("trust after the clear = %+v, want null", group.Trust)
	}

	checkFullSync(ctx, t, env, g)
}

// checkFullSync turns full sync on with the access token of a site
// administrator. The next sign-in adds the membership of the protected group,
// which has no trust of its own. The closed group stays closed.
func checkFullSync(ctx context.Context, t *testing.T, env *e2e.Env, g dirGroups) {
	t.Helper()

	alice := env.PrincipalIDOfSubject(ctx, t, e2e.LDAPTLSProvider+":"+ldapE2EUUID)
	member := "/api/server/groups/" + g.ids[claimProtected] + "/members/" + alice

	principalCallWithToken(ctx, t, env, principalStep{http.MethodDelete, member, "", http.StatusNoContent}, nil)
	g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
	wantGroupsOfAlice(ctx, t, env, claimOpen, claimReaders)

	for _, body := range []string{`{"principal.fullSync":true}`, `{"principal.fullSync":false}`} {
		read, _ := settingsRead(ctx, t, env, settingsRoute)
		settingsWant(ctx, t, env, settingsReq{
			path: settingsRoute, body: body, ifMatch: read.Header.Get("ETag"),
		}, settingsAnswer{status: http.StatusOK, code: ""})

		// The members stay when full sync is off.
		g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
		wantGroupsOfAlice(ctx, t, env, claimOpen, claimProtected, claimReaders, claimWriters)
	}
}

// wantGroupsOfAlice fails unless the active groups of alice are want.
func wantGroupsOfAlice(ctx context.Context, t *testing.T, env *e2e.Env, want ...string) {
	t.Helper()

	got := env.GroupNamesOfSubject(ctx, t, e2e.LDAPTLSProvider+":"+ldapE2EUUID)
	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Fatalf("groups of alice = %v, want %v", got, want)
	}
}

// checkClaimAudit fails unless the log of the installation holds one add entry
// for each of the open group and the group that reads, one refusal entry for
// each of the closed group and the two protected groups, and no other add or refusal entry.
func checkClaimAudit(ctx context.Context, t *testing.T, env *e2e.Env, ids map[string]string) {
	t.Helper()

	entries, err := fetchAuditEntries(ctx, env, "@server")
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	added, refused := map[string]int{}, map[string]int{}

	for i := range entries {
		switch entries[i].Action {
		case "group-claim:add-member":
			added[entries[i].Object]++
		case "group-claim:refuse-member":
			refused[entries[i].Object]++
		default:
		}
	}

	checkOneEach(t, "add", added, ids, claimOpen, claimReaders)
	checkOneEach(t, "refusal", refused, ids, claimClosed, claimProtected, claimWriters)
}

// checkOneEach fails unless got counts one entry for each group of names and
// no other entry.
func checkOneEach(t *testing.T, kind string, got map[string]int, ids map[string]string, names ...string) {
	t.Helper()

	want := make(map[string]int, len(names))
	for _, name := range names {
		want["group:"+ids[name]] = 1
	}

	if !maps.Equal(got, want) {
		t.Errorf("%s entries = %v, want one each for %q", kind, got, names)
	}
}
