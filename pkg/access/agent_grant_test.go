package access_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestAgentCannotJoinAGroupOrHoldAProtectedRole proves that the grant
// service refuses a grant of a protected role to a principal of the kind
// agent: Dusty holds its ceiling grants only.
func TestAgentCannotJoinAGroupOrHoldAProtectedRole(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)

	_, err := f.svc.Grant(ctx, grantEntry(), agentGranter(), access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.ServerObject(),
		Role:      access.RoleSiteAdministrator,
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID},
	})
	if !errors.Is(err, access.ErrInvalid) {
		t.Fatalf("grant the protected role to the agent = %v, want ErrInvalid", err)
	}

	grants, err := f.store.GrantsOf(ctx, access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID})
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 0 {
		t.Fatalf("grants of the agent = %+v, want none", grants)
	}

	assertOneGrantDenial(t, f, access.RoleSiteAdministrator, "a protected role is not for an agent")
}

// TestAgentCannotHoldARoleThatGivesAccess proves that the grant service refuses
// an agent a custom role with one data action that gives access to others, also
// on one namespace, and records the refusal. No action of the role is
// sensitive.
func TestAgentCannotHoldARoleThatGivesAccess(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)
	role := f.customRole(t, identity.ActionNamespaceManageAccess)
	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	_, err := f.svc.Grant(ctx, grantEntry(), agentGranter(), access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: role.ID, Subject: subject,
	})
	if !errors.Is(err, access.ErrInvalid) || !strings.Contains(err.Error(), "is protected") {
		t.Fatalf("grant the role that gives access to the agent = %v, want ErrInvalid from the guard", err)
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 0 {
		t.Fatalf("grants of the agent = %+v, want none", grants)
	}

	assertOneGrantDenial(t, f, role.ID, "a protected role is not for an agent")
}

// TestGrantRefusalHidesTheKindOfTheGranteeFromAnUnauthorizedCaller proves that
// a caller without the right to grant a protected role gets the same error for
// an agent and for a person, and that the refusal of an agent writes no entry.
// With the agent check before the authorization of the granter, the agent gets
// ErrInvalid and an entry, and the test fails.
func TestGrantRefusalHidesTheKindOfTheGranteeFromAnUnauthorizedCaller(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)
	carol := f.person(t, "carol")
	f.person(t, "bob")

	bob, err := f.store.GetPrincipalBySubject(ctx, "bob")
	if err != nil {
		t.Fatalf("read bob: %v", err)
	}

	grant := func(id string) error {
		_, err := f.svc.Grant(ctx, grantEntry(), carol, access.GrantInput{
			ExpiresAt: nil,
			Object:    identity.ServerObject(),
			Role:      access.RoleSiteAdministrator,
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: id},
		})

		return err
	}

	agentErr, personErr := grant(dusty.ID), grant(bob.ID)
	if agentErr == nil || personErr == nil {
		t.Fatalf("grants by a caller with no right = %v and %v, want two errors", agentErr, personErr)
	}

	if errors.Is(agentErr, access.ErrInvalid) || agentErr.Error() != personErr.Error() {
		t.Fatalf("error for an agent = %q, error for a person = %q, want the same authorization error",
			agentErr, personErr)
	}

	listing, listErr := f.store.List(ctx, audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("list the audit entries: %v", listErr)
	}

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeDenied {
			t.Fatalf("denied entry = %+v, want none: it would name the kind of the grantee", listing.Entries[i])
		}
	}
}

// assertOneGrantDenial checks that the store of f holds exactly one denied
// entry, on the role with the ID role, by the granter admin, with the cause
// cause.
func assertOneGrantDenial(t *testing.T, f *fixture, role, cause string) {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	var denied []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeDenied {
			denied = append(denied, listing.Entries[i])
		}
	}

	if len(denied) != 1 {
		t.Fatalf("denied entries = %d, want 1", len(denied))
	}

	if denied[0].Object != access.RoleRef(role) || denied[0].Subject != "admin" {
		t.Fatalf("denied entry = %+v, want the object of the protected role", denied[0])
	}

	if len(denied[0].Changes) != 1 || denied[0].Changes[0].Key != "cause" || denied[0].Changes[0].New != cause {
		t.Fatalf("changes of the denied entry = %+v, want the cause %q", denied[0].Changes, cause)
	}
}

// makeAgent stores a person sponsor and the agent dusty in the store of f,
// and returns the agent.
func makeAgent(t *testing.T, f *fixture) principal.Principal {
	t.Helper()

	ctx := t.Context()

	sponsors, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      f.store,
		Guard:      principal.AdminOnlyGuard{},
		GroupReach: nil,
		Namespaces: nil,
		Tokens:     nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	sponsor, err := sponsors.CreatePrincipal(ctx, grantEntry(), principal.Input{
		Subject: "sponsor@example.com", DisplayName: "", Kind: principal.KindPerson,
	})
	if err != nil {
		t.Fatalf("create the sponsor: %v", err)
	}

	dusty, err := sponsors.CreateAgent(ctx, grantEntry(), principal.AgentInput{
		Subject: "dusty", Sponsors: []string{sponsor.ID}, FallbackGroup: "", Creator: sponsor.ID,
	})
	if err != nil {
		t.Fatalf("create the agent: %v", err)
	}

	return dusty
}

// agentGranter is the administrator that grants the roles of the tests.
func agentGranter() identity.Principal {
	return identity.Principal{
		Subject:                "admin",
		DisplayName:            "",
		Admin:                  true,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   identity.KindPerson,
		Credential:             "",
		JobID:                  "",
	}
}

// failNthDirectory fails the principal read with the number failAt and
// answers each other read from the store. The two reads of the grant checks
// (the subject, and its namespace) come first, so the third read is the one
// of the protected-role guard.
type failNthDirectory struct {
	access.Directory

	reads  atomic.Int32
	failAt int32
}

func (d *failNthDirectory) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if d.reads.Add(1) == d.failAt {
		return principal.Principal{}, errNoPrincipal
	}

	return d.Directory.GetPrincipal(ctx, id)
}

// TestGrantRefusesAProtectedRoleWhenTheGranteeCannotBeRead proves that the
// protected-role rule fails closed: a grantee that the directory cannot read
// may be an agent, so the grant is refused, and no grant is stored.
func TestGrantRefusesAProtectedRoleWhenTheGranteeCannotBeRead(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)

	svc, err := access.NewService(access.ServiceConfig{
		Store:      f.store,
		Directory:  &failNthDirectory{Directory: f.store, reads: atomic.Int32{}, failAt: 3},
		Namespaces: f.store,
		Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
			Collections: f.units, Units: f.store,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	_, err = svc.Grant(ctx, grantEntry(), agentGranter(), access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.ServerObject(), Role: access.RoleSiteAdministrator, Subject: subject,
	})
	if !errors.Is(err, errNoPrincipal) {
		t.Fatalf("grant with a failed grantee read = %v, want the read error", err)
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 0 {
		t.Fatalf("grants of the agent = %+v, want none", grants)
	}

	assertOneGrantDenial(t, f, access.RoleSiteAdministrator, "the grantee of a protected role cannot be read")
}

// errAppendFailed is the error of failingAppendStore.
var errAppendFailed = errors.New("append failed")

// failingAppendStore fails each append of a server entry and answers each
// other call from the store.
type failingAppendStore struct {
	access.Store
}

func (failingAppendStore) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAppendFailed
}

// TestGrantRefusalKeepsTheAppendError proves that a refused grant of a
// protected role to an agent stays refused when the append of its denied
// entry fails: the error holds the refusal and the append error, and no grant
// is stored.
func TestGrantRefusalKeepsTheAppendError(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)

	svc, err := access.NewService(access.ServiceConfig{
		Store:      failingAppendStore{Store: f.store},
		Directory:  f.store,
		Namespaces: f.store,
		Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
			Collections: f.units, Units: f.store,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	_, err = svc.Grant(ctx, grantEntry(), agentGranter(), access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.ServerObject(), Role: access.RoleSiteAdministrator, Subject: subject,
	})
	if !errors.Is(err, access.ErrInvalid) {
		t.Fatalf("grant with a failed append = %v, want ErrInvalid", err)
	}

	if !errors.Is(err, errAppendFailed) {
		t.Fatalf("grant with a failed append = %v, want the append error too", err)
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 0 {
		t.Fatalf("grants of the agent = %+v, want none", grants)
	}
}

// TestConnectGrantCheckRefusesAProtectedRoleForAnAgent runs the check of the
// connect write in the transaction of a real grant write: a protected role
// for an agent is refused and stores no grant, and a ceiling role passes.
func TestConnectGrantCheckRefusesAProtectedRoleForAnAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)
	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	cases := []struct {
		id      string
		object  identity.Object
		role    string
		wantErr error
	}{
		{
			id: "grt-connect-protected", object: identity.ServerObject(),
			role: access.RoleSiteAdministrator, wantErr: access.ErrInvalid,
		},
		// A role of no principal action cannot go on a principal object.
		{
			id: "grt-connect-wrong-kind", object: identity.PrincipalObject(dusty.ID),
			role: access.RoleAgentToolsRead, wantErr: access.ErrInvalid,
		},
		{id: "grt-connect-ceiling", object: identity.ServerObject(), role: access.RoleAgentToolsRead, wantErr: nil},
	}

	for _, tc := range cases {
		g := access.Grant{
			ExpiresAt: nil,
			CreatedAt: time.Unix(0, 0), Condition: nil, Object: tc.object, ID: tc.id,
			Role: tc.role, CreatedBy: "admin", Subject: subject,
		}

		check, err := f.svc.ConnectGrantCheck(ctx, agentGranter(), g)
		if err != nil {
			t.Fatalf("ConnectGrantCheck of %s = %v, want nil", tc.role, err)
		}

		fence, e := storetest.GrantWrite(t, f.store, g.Object, g.CreatedAt, access.GrantRef(g))

		err = f.store.CreateGrant(ctx, g, fence, e, check)
		if tc.wantErr == nil && err != nil {
			t.Fatalf("grant of %s with the connect check = %v, want nil", tc.role, err)
		}

		if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Fatalf("grant of %s with the connect check = %v, want %v", tc.role, err, tc.wantErr)
		}
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 1 || grants[0].Role != access.RoleAgentToolsRead {
		t.Fatalf("grants of the agent = %+v, want the ceiling grant only", grants)
	}
}

// TestConnectGrantCheckProtectedRoleGuardRefuses reaches the protected role
// guard of the connect check by itself. The role site-administrator goes on
// the installation, where the role-on-object check passes, and the granter is
// an administrator, so the authorization passes too. Only the protected role
// guard refuses the grant, and it stores none.
func TestConnectGrantCheckProtectedRoleGuardRefuses(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)
	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	g := access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0), Condition: nil, Object: identity.ServerObject(), ID: "grt-connect-guard",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin", Subject: subject,
	}

	check, err := f.svc.ConnectGrantCheck(ctx, agentGranter(), g)
	if err != nil {
		t.Fatalf("ConnectGrantCheck = %v, want nil", err)
	}

	fence, e := storetest.GrantWrite(t, f.store, g.Object, g.CreatedAt, access.GrantRef(g))

	err = f.store.CreateGrant(ctx, g, fence, e, check)
	if err == nil || !errors.Is(err, access.ErrInvalid) || !strings.Contains(err.Error(), "is protected") {
		t.Fatalf("grant of a protected role with the connect check = %v, want ErrInvalid from the guard", err)
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 0 {
		t.Fatalf("grants of the agent = %+v, want none", grants)
	}
}

// TestConnectGrantCheckAuthorizesTheGranter runs the check of the connect
// write in the transaction of a real grant write, with a granter that is not
// an administrator and manages the access of the namespace beta only: the
// ceiling grant on the installation, which needs server:manage-agent, and
// the ceiling grant on a namespace that the granter cannot manage are denied
// and store no grant. The namespace that the granter manages passes.
func TestConnectGrantCheckAuthorizesTheGranter(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)
	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	carol := f.person(t, "carol")
	f.grant(t, prn("carol"), access.RoleAdmin, identity.NamespaceObject("beta"))

	cases := []struct {
		id      string
		object  identity.Object
		role    string
		wantErr error
	}{
		{
			id: "grt-connect-server", object: identity.ServerObject(),
			role: access.RoleAgentToolsRead, wantErr: identity.ErrDenied,
		},
		{
			id: "grt-connect-acme", object: identity.NamespaceObject("acme"),
			role: access.RoleAgentTools, wantErr: identity.ErrDenied,
		},
		{id: "grt-connect-beta", object: identity.NamespaceObject("beta"), role: access.RoleAgentTools, wantErr: nil},
	}

	for _, tc := range cases {
		g := access.Grant{
			ExpiresAt: nil,
			CreatedAt: time.Unix(0, 0), Condition: nil, Object: tc.object, ID: tc.id,
			Role: tc.role, CreatedBy: carol.Subject, Subject: subject,
		}

		check, err := f.svc.ConnectGrantCheck(ctx, carol, g)
		if err != nil {
			t.Fatalf("ConnectGrantCheck of %s = %v, want nil", tc.id, err)
		}

		fence, e := storetest.GrantWrite(t, f.store, g.Object, g.CreatedAt, access.GrantRef(g))

		err = f.store.CreateGrant(ctx, g, fence, e, check)
		if tc.wantErr == nil && err != nil {
			t.Fatalf("grant %s with the connect check = %v, want nil", tc.id, err)
		}

		if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Fatalf("grant %s with the connect check = %v, want %v", tc.id, err, tc.wantErr)
		}
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	got := make([]string, 0, len(grants))
	for _, g := range grants {
		got = append(got, g.Object.String())
	}

	slices.Sort(got)

	if want := []string{identity.NamespaceObject("beta").String()}; !slices.Equal(got, want) {
		t.Fatalf("objects of the grants of the agent = %q, want %q", got, want)
	}
}

// TestConnectGrantCheckFailsClosedOnAReadError proves that a failed read of
// the chain of the object, before the write, and a failed read of the role,
// in the write, each return the error and store no grant.
func TestConnectGrantCheckFailsClosedOnAReadError(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)
	subject := access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: f.store, Callers: f.store, Collections: f.units, Units: f.store,
		Principals: discoveryFailingPrincipals{PrincipalNamespaces: f.store},
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	failingChain, err := access.NewService(access.ServiceConfig{
		Store: f.store, Directory: f.store, Namespaces: f.store, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
			Collections: f.units, Units: f.store,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	chainGrant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0), Condition: nil, Object: identity.PrincipalObject(dusty.ID),
		ID: "grt-connect-chain", Role: access.RoleTokenManager, CreatedBy: "admin", Subject: subject,
	}

	if check, chainErr := failingChain.ConnectGrantCheck(ctx, agentGranter(), chainGrant); !errors.Is(
		chainErr, errReadFailed,
	) || check != nil {
		t.Fatalf("ConnectGrantCheck with a failed chain read = %v, want the read error and no check", chainErr)
	}

	// A built-in role is read from the code, so only a custom role reads the
	// store in the write.
	role := f.customRole(t, identity.ActionPrincipalManageTokens)
	roleGrant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0), Condition: nil, Object: identity.ServerObject(),
		ID: "grt-connect-role", Role: role.ID, CreatedBy: "admin", Subject: subject,
	}

	check, err := f.svc.ConnectGrantCheck(ctx, agentGranter(), roleGrant)
	if err != nil {
		t.Fatalf("ConnectGrantCheck of a custom role = %v, want nil before the write", err)
	}

	if checkErr := check(ctx, failingRoleReads{GrantReads: nil}); !errors.Is(checkErr, errReadFailed) {
		t.Fatalf("connect check with a failed role read = %v, want the read error", checkErr)
	}

	grants, err := f.store.GrantsOf(ctx, subject)
	if err != nil {
		t.Fatalf("grants of the agent: %v", err)
	}

	if len(grants) != 0 {
		t.Fatalf("grants of the agent = %+v, want none", grants)
	}
}

// TestConnectGrantCheckRefusesAnObjectOfNoKind sends a ceiling grant on the
// caller object, which has no object kind, to the check of the connect write
// directly. The check refuses it with its own error before the role-on-object
// check runs.
func TestConnectGrantCheckRefusesAnObjectOfNoKind(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	dusty := makeAgent(t, f)

	g := access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0), Condition: nil, Object: identity.CallerObject(), ID: "grt-connect-caller",
		Role: access.RoleAgentToolsRead, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: dusty.ID},
	}

	check, err := f.svc.ConnectGrantCheck(ctx, agentGranter(), g)
	if err != nil {
		t.Fatalf("ConnectGrantCheck on the caller object = %v, want nil before the write", err)
	}

	// A built-in role is read from the code, so the check reads no store
	// before the kind guard.
	err = check(ctx, failingRoleReads{GrantReads: nil})
	if !errors.Is(err, access.ErrInvalid) || !strings.Contains(err.Error(), "takes no ceiling grant") {
		t.Fatalf("connect check on the caller object = %v, want ErrInvalid from the kind guard", err)
	}
}

// failingRoleReads fails each read of the roles. The role read is the first
// read of the connect check, so the other reads stay unset: a check that
// goes on after the failed read stops the test.
type failingRoleReads struct {
	access.GrantReads
}

func (failingRoleReads) GetRoles(context.Context, []string) ([]access.Role, error) {
	return nil, errReadFailed
}

// grantEntry is the audit entry of a grant change in the scope @server.
func grantEntry() audit.Entry {
	return audit.Entry{
		At:            time.Time{},
		Namespace:     audit.ServerScope,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "server:manage-access",
		Object:        "grant:test",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "agent-grant-test",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}
