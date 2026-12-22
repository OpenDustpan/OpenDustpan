package dustpan_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress/plainconn"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// claimKeeperGroup is the group of TestSignInRefusesAClaimAddThatGivesMoreReach.
// It holds token-manager on a service principal of the installation, so the
// group is protected. It trusts the identity provider, so only the cover rule
// can refuse a claim add.
const claimKeeperGroup = "bot-keepers"

// TestSignInRefusesAClaimAddThatGivesMoreReach signs alice in through the
// route of the server with an LDAP provider whose directory puts alice in the
// group bot-keepers, which has a mapping. The group holds token-manager on a
// service principal of the installation, and that service holds viewer on
// acme. The group trusts the identity provider. Alice holds no grant, so her reach does not cover the reach of the
// service. The server refuses the add with an audit entry, as a member add
// through the API does. Remove the cover rule of the claim add and the test
// fails.
func TestSignInRefusesAClaimAddThatGivesMoreReach(t *testing.T) {
	t.Parallel()

	dir := ldaptest.Start(t)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapAliceUUID}}, UserName: "alice", Password: ldapAlicePassword,
	})
	dir.AddGroup(ldaptest.Group{
		Name: claimKeeperGroup, Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkMemberOf,
	})

	provider := ldapProvider()
	provider.ID, provider.URL, provider.RootCAs = "tls-ldap", dir.LDAPSURL(), dir.CertPool()
	provider.BindDN, provider.BaseDN = ldaptest.ServiceDN, ldaptest.BaseDN
	provider.BindPassword = session.NewPassword(dir.ServicePassword())
	provider.EmailAttribute, provider.NameAttribute = "", ""
	provider.Groups, provider.GroupBaseDN = "memberOf", ldaptest.GroupsDN
	provider.GroupMemberOfAttribute, provider.GroupNameAttribute = "memberOf", "cn"

	st := openAuditStore(t)
	groupID := seedKeeperGroup(t, st)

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

	signInAlice(t, srv)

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

	if len(member) != 0 {
		t.Fatalf("groups of alice = %v, want none: the reach of alice does not cover the group", member)
	}

	refused, added := claimEntries(t, st)
	want := "the member does not cover the reach of the group"

	if got := refused["group:"+groupID]; len(got) != 1 || got[0] != want {
		t.Errorf("refusal reasons of group %s = %q, want [%q]", groupID, got, want)
	}

	if len(added) != 0 {
		t.Errorf("add entries = %v, want none", added)
	}
}

// signInAlice signs alice in through the password route of the provider
// tls-ldap and requires the answer 204.
func signInAlice(t *testing.T, srv *dustpan.Server) {
	t.Helper()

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
}

// seedKeeperGroup stores the namespace acme, a service principal of the
// installation with viewer on acme, the trusted group bot-keepers with token-manager on that service, and
// a mapping of the group for the provider tls-ldap. It returns the group ID.
func seedKeeperGroup(t *testing.T, st *sqlite.Store) string {
	t.Helper()

	at := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)

	err := st.CreateNamespace(t.Context(), namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "acme", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	})
	if err != nil {
		t.Fatalf("create namespace acme: %v", err)
	}

	bot := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-acmebot", Subject: "acme-bot",
		DisplayName: "acme-bot", Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	if err := st.CreatePrincipal(t.Context(), bot, storetest.ServerChange(at, principal.Ref(bot.ID))); err != nil {
		t.Fatalf("create the service: %v", err)
	}

	g := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-botkeepers", Name: claimKeeperGroup, Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := st.CreateGroup(t.Context(), g, storetest.ServerChange(at, "group:"+g.ID)); err != nil {
		t.Fatalf("create group %s: %v", claimKeeperGroup, err)
	}

	mapping := principal.GroupMapping{
		CreatedAt: at, Source: principal.MembershipSourceLDAP, SourceID: "tls-ldap", ClaimValue: claimKeeperGroup,
		GroupID: g.ID, CreatedBy: "admin",
	}
	if err := st.PutGroupMapping(t.Context(), mapping, storetest.ServerChange(at, "group-mapping:"+g.ID)); err != nil {
		t.Fatalf("map %s: %v", claimKeeperGroup, err)
	}

	seedGrant(t, st, at, access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.NamespaceObject("acme"),
		ID: "grt-claim-botview", Role: access.RoleViewer, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: bot.ID},
	})
	seedGrant(t, st, at, access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.PrincipalObject(bot.ID),
		ID: "grt-claim-keepers", Role: access.RoleTokenManager, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: g.ID},
	})

	trust, trustErr := principal.NewGroupTrust("admin", at)
	if trustErr != nil {
		t.Fatalf("NewGroupTrust: %v", trustErr)
	}

	allow := func(context.Context, principal.GroupReads) error { return nil }
	if err := st.SetGroupTrust(t.Context(), g.ID, trust, storetest.ServerChange(at, "group:"+g.ID), allow); err != nil {
		t.Fatalf("trust the identity provider for %s: %v", claimKeeperGroup, err)
	}

	return g.ID
}

// seedGrant stores g with the fence of its object.
func seedGrant(t *testing.T, st *sqlite.Store, at time.Time, g access.Grant) {
	t.Helper()

	fence, entry := storetest.GrantWrite(t, st, g.Object, at, "grant:"+g.ID)
	if err := st.CreateGrant(t.Context(), g, fence, entry, nil); err != nil {
		t.Fatalf("create grant %s: %v", g.ID, err)
	}
}
