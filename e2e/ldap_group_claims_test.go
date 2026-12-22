//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/ldaptest"
)

// Groups of the directory in the group claim steps. Each name is also the
// name of a stored group with a mapping at the TLS provider.
const (
	claimOpen      = "open-team"
	claimClosed    = "closed-team"
	claimProtected = "operators"
)

// TestLDAPGroupClaims signs a person in through an LDAP provider that reads
// memberOf, on each store. The directory puts the person in three groups and
// each has a mapping. The sign-in adds the membership of the open group. It
// refuses the group that a person closed to the identity provider and the
// group that holds a sensitive action on the installation, and writes one
// audit entry for each refusal.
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

	for _, name := range []string{claimOpen, claimClosed, claimProtected} {
		dir.AddGroup(ldaptest.Group{Name: name, Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkMemberOf})
	}

	env := e2e.NewEnvWithLDAPGroups(ctx, t, cli, store, dir)
	checkReady(ctx, t, env)

	ids := env.SeedClaimGroups(ctx, t, e2e.LDAPTLSProvider, []e2e.ClaimGroup{
		{Name: claimOpen, Closed: false, Protected: false},
		{Name: claimClosed, Closed: true, Protected: false},
		{Name: claimProtected, Closed: false, Protected: true},
	})

	c := ldapClient{env: env, browser: env.BrowserClient(t)}
	c.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
	c.checkSession(ctx, t)

	got := env.GroupNamesOfSubject(ctx, t, e2e.LDAPTLSProvider+":"+ldapE2EUUID)
	if len(got) != 1 || got[0] != claimOpen {
		t.Fatalf("groups of alice = %v, want only %q", got, claimOpen)
	}

	env.PrepareFreshAdmin(ctx, t)
	checkClaimAudit(ctx, t, env, ids)
	checkGroupTrust(ctx, t, env, dirGroups{ids: ids, client: c})
	checkProtectingGrant(ctx, t, env, dirGroups{ids: ids, client: c})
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

	wantGroupsOfAlice(ctx, t, env, claimOpen, claimProtected)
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
	wantGroupsOfAlice(ctx, t, env, claimOpen)

	for _, body := range []string{`{"principal.fullSync":true}`, `{"principal.fullSync":false}`} {
		read, _ := settingsRead(ctx, t, env, settingsRoute)
		settingsWant(ctx, t, env, settingsReq{
			path: settingsRoute, body: body, ifMatch: read.Header.Get("ETag"),
		}, settingsAnswer{status: http.StatusOK, code: ""})

		// The members stay when full sync is off.
		g.client.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
		wantGroupsOfAlice(ctx, t, env, claimOpen, claimProtected)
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
// for the open group and one refusal entry for each of the closed group and
// the protected group, and no other add or refusal entry.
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

	if len(added) != 1 || added["group:"+ids[claimOpen]] != 1 {
		t.Errorf("add entries = %v, want one for group %s", added, claimOpen)
	}

	if len(refused) != 2 || refused["group:"+ids[claimClosed]] != 1 || refused["group:"+ids[claimProtected]] != 1 {
		t.Errorf("refusal entries = %v, want one each for %s and %s", refused, claimClosed, claimProtected)
	}
}
