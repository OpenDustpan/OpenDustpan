package server

// Fail-closed checks of the agent list and the agent error codes.
//
// This file is an internal test, not a black-box _test package: each test
// sends hostile input to one unexported guard (agentPrincipalsOf,
// classifyPrincipal) alone. Through the HTTP handler, the stores always hold
// the agent record with its principal, because the connect writes both in
// one transaction and the restore refuses a record without its principal,
// and a grant read fails only on a broken store. So a black-box test cannot
// send a missing record or a failed grant read to the guard by itself.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAgentPrincipalsOfFailsClosedWithoutTheAccessStore proves that the agent
// list answers an error and no row when the handler holds no access store,
// and that the error classifies as a server error and not as a success.
func TestAgentPrincipalsOfFailsClosedWithoutTheAccessStore(t *testing.T) {
	t.Parallel()

	h := new(Handler)

	res, err := h.agentPrincipalsOf(t.Context(), agentListCaller(), nil, principal.Page[principal.Principal]{
		Items: []principal.Principal{}, NextCursor: "", Total: 0,
	})
	if !errors.Is(err, errNoAccessStore) {
		t.Fatalf("agentPrincipalsOf without the access store = %v, want errNoAccessStore", err)
	}

	if res.body != nil || res.status != 0 {
		t.Fatalf("agentPrincipalsOf without the access store = %+v, want no row", res)
	}
}

var errGrantReadFailed = errors.New("the grants cannot be read")

// recordStore answers the read of the agent record and no other read.
type recordStore struct {
	principal.Store

	err error
}

func (s recordStore) GetAgentRecord(
	_ context.Context, id string,
) (principal.AgentRecord, []principal.AgentSponsor, error) {
	if s.err != nil {
		return principal.AgentRecord{}, nil, s.err
	}

	rec := principal.AgentRecord{PrincipalID: id, FallbackGroupID: "", CreatorID: "prn-sponsor", CreatedAt: time.Time{}}
	sponsor := principal.AgentSponsor{PrincipalID: id, SponsorID: "prn-sponsor", AddedBy: "", AddedAt: time.Time{}}

	return rec, []principal.AgentSponsor{sponsor}, nil
}

// noDirectory and noNamespaces are the ports that the access service needs
// to exist. The list of the agents reads neither of them.
type noDirectory struct{ access.Directory }

type noNamespaces struct{ access.Namespaces }

// grantStore answers the read of the grants of a subject and no other read.
type grantStore struct {
	access.Store

	grants []access.Grant
	err    error
}

func (s grantStore) GrantsOf(context.Context, access.Subject) ([]access.Grant, error) {
	return s.grants, s.err
}

// agentListFixture returns a handler over the two stores and a page with one
// agent principal.
func agentListFixture(
	t *testing.T, records recordStore, grants grantStore,
) (*Handler, *principal.Service, principal.Page[principal.Principal]) {
	t.Helper()

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: records, Guard: principal.AdminOnlyGuard{}, GroupReach: nil,
		Namespaces: nil, Tokens: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	acc, err := access.NewService(access.ServiceConfig{
		Store: grants, Directory: noDirectory{Directory: nil}, Namespaces: noNamespaces{Namespaces: nil},
		Authorizer: new(access.Authorizer),
		Reach: access.ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: nil, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	h := new(Handler)
	h.access = acc

	page := principal.Page[principal.Principal]{
		Items: []principal.Principal{{
			CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{}, ID: "prn-agent",
			Subject: principal.AgentSubject, DisplayName: "", Kind: principal.KindAgent, Source: "",
			Namespace: "", GroupCount: 0, BreakGlass: false,
		}},
		NextCursor: "", Total: 1,
	}

	return h, svc, page
}

// TestAgentPrincipalsOfFailsClosedWithoutTheRecord proves that an agent
// principal with no agent record makes the list answer an error and no row.
// With the guard after the read of the record removed, the list answers the
// principal with no sponsors and no creator, and the test fails.
func TestAgentPrincipalsOfFailsClosedWithoutTheRecord(t *testing.T) {
	t.Parallel()

	h, svc, page := agentListFixture(
		t, recordStore{Store: nil, err: principal.ErrNotFound}, grantStore{Store: nil, grants: nil, err: nil},
	)

	res, err := h.agentPrincipalsOf(t.Context(), agentListCaller(), svc, page)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("agentPrincipalsOf of an agent without a record = %v, want ErrNotFound", err)
	}

	if res.body != nil || res.status != 0 {
		t.Fatalf("agentPrincipalsOf of an agent without a record = %+v, want no row", res)
	}
}

// TestAgentPrincipalsOfFailsClosedOnAFailedGrantRead proves that a failed read
// of the ceiling grants makes the list answer an error and no row. With the
// guard after the grant read removed, the list answers the row with no
// ceiling grants, and the test fails.
func TestAgentPrincipalsOfFailsClosedOnAFailedGrantRead(t *testing.T) {
	t.Parallel()

	h, svc, page := agentListFixture(
		t, recordStore{Store: nil, err: nil}, grantStore{Store: nil, grants: nil, err: errGrantReadFailed},
	)

	res, err := h.agentPrincipalsOf(t.Context(), agentListCaller(), svc, page)
	if !errors.Is(err, errGrantReadFailed) {
		t.Fatalf("agentPrincipalsOf with a failed grant read = %v, want the read error", err)
	}

	if res.body != nil || res.status != 0 {
		t.Fatalf("agentPrincipalsOf with a failed grant read = %+v, want no row", res)
	}
}

// TestClassifyPrincipalMapsTheAgentCodes proves that a refused sponsor list
// answers 400 agent.sponsor-invalid and the subject of the agent record for
// another kind answers 400 agent.subject-reserved, and not the general codes
// that the same errors also wrap.
func TestClassifyPrincipalMapsTheAgentCodes(t *testing.T) {
	t.Parallel()

	noSponsor := principal.ValidateAgentRecord(principal.AgentInput{
		Subject: principal.AgentSubject, Sponsors: nil, FallbackGroup: "", Creator: "prn-admin",
	})
	repeated := principal.ValidateAgentRecord(principal.AgentInput{
		Subject: principal.AgentSubject, Sponsors: []string{"prn-a", "prn-a"}, FallbackGroup: "", Creator: "prn-a",
	})

	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{name: "no sponsor", err: noSponsor, code: errcode.AgentSponsorInvalid},
		{name: "repeated sponsor", err: repeated, code: errcode.AgentSponsorInvalid},
		{
			name: "wrapped sponsor sentinel",
			err:  fmt.Errorf("connect: %w", principal.ErrAgentSponsorInvalid),
			code: errcode.AgentSponsorInvalid,
		},
		{name: "agent subject", err: principal.ValidateSubject(principal.AgentSubject), code: errcode.AgentSubjectReserved},
		{name: "admin subject", err: principal.ValidateSubject("admin"), code: errcode.PrincipalReservedSubject},
	} {
		got, ok := classifyPrincipal(tc.err)
		if !ok {
			t.Fatalf("classifyPrincipal of %s (%v) did not map the error", tc.name, tc.err)
		}

		if got.status != http.StatusBadRequest || got.code != tc.code {
			t.Errorf("classifyPrincipal of %s = %d %q, want 400 %q", tc.name, got.status, got.code, tc.code)
		}
	}
}

// agentListCaller returns the caller of the internal tests of the agent list.
func agentListCaller() identity.Principal {
	return identity.Principal{
		Subject: "reader", DisplayName: "reader", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: "", JobID: "",
	}
}

// errAuthorizerDown is the error of ceilingAuthorizer when it fails.
var errAuthorizerDown = errors.New("the authorizer cannot read its store")

// ceilingAuthorizer answers err for every check.
type ceilingAuthorizer struct {
	identity.Authorizer

	err error
}

func (a ceilingAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return a.err
}

// TestAgentPrincipalsOfChecksTheReadOfEachCeilingGrant sends a ceiling grant on
// the installation to the agent list alone, with an authorizer that denies, one
// that fails and one that allows. A denial leaves the grant out of the row. A
// failure answers the error and no row. An allow keeps the grant. Remove the
// read check of the ceiling grants and the first two cases fail.
func TestAgentPrincipalsOfChecksTheReadOfEachCeilingGrant(t *testing.T) {
	t.Parallel()

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: time.Time{}, Condition: nil, Object: identity.ServerObject(),
		ID: "grt-ceiling", Role: access.RoleAgentToolsRead, CreatedBy: "prn-sponsor",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-agent"},
	}

	cases := []struct {
		name   string
		err    error
		grants int
		failed bool
	}{
		{name: "a denial", err: fmt.Errorf("%w: no read-access", identity.ErrDenied), grants: 0, failed: false},
		{name: "a failure", err: errAuthorizerDown, grants: 0, failed: true},
		{name: "an allow", err: nil, grants: 1, failed: false},
	}

	for _, tc := range cases {
		h, svc, page := agentListFixture(
			t, recordStore{Store: nil, err: nil}, grantStore{Store: nil, grants: []access.Grant{grant}, err: nil},
		)
		h.authz = ceilingAuthorizer{Authorizer: nil, err: tc.err}

		res, err := h.agentPrincipalsOf(t.Context(), agentListCaller(), svc, page)
		if tc.failed {
			if !errors.Is(err, errAuthorizerDown) || res.body != nil {
				t.Errorf("%s: agentPrincipalsOf = %+v, %v, want the error and no row", tc.name, res, err)
			}

			continue
		}

		list, ok := res.body.(agentPrincipalListResponse)
		if err != nil || !ok || len(list.Principals) != 1 || len(list.Principals[0].CeilingGrants) != tc.grants {
			t.Errorf("%s: agentPrincipalsOf = %+v, %v, want one row with %d ceiling grants",
				tc.name, res, err, tc.grants)
		}
	}
}

// objectAuthorizer allows only the pairs of action and object in allow and
// denies every other check. The object "*" allows the action on every object,
// as a grant on the installation does.
type objectAuthorizer struct {
	identity.Authorizer

	allow map[identity.Action]string
}

func (a objectAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, act identity.Action, obj identity.Object,
) error {
	if want, ok := a.allow[act]; ok && (want == "*" || want == obj.String()) {
		return nil
	}

	return fmt.Errorf("%w: %s on %s", identity.ErrDenied, act, obj.String())
}

// TestReadableCeilingGrantsChecksEachObject sends ceiling grants on the
// installation, on two namespaces, on a collection and on a principal to the
// read check alone. The authorizer allows server:read-access on every object
// and namespace:read-access on the namespace "team-a" only. The
// check keeps the grant on the installation and the grant on "team-a". It
// leaves out the grant on "team-b", which the caller may not read, and the
// grants on objects of other kinds, which no read action covers. Check the
// installation action for every object, check each grant on the
// installation, or give an object of another kind a read action, and the
// test fails.
func TestReadableCeilingGrantsChecksEachObject(t *testing.T) {
	t.Parallel()

	objects := []string{"@server", "team-a", "team-b", "team-a/infra", "principal:prn-sponsor"}

	grants := make([]access.Grant, 0, len(objects))
	for i, s := range objects {
		obj, err := identity.ParseObject(s)
		if err != nil {
			t.Fatalf("ParseObject(%q): %v", s, err)
		}

		grants = append(grants, access.Grant{
			ExpiresAt: nil, CreatedAt: time.Time{}, Condition: nil, Object: obj,
			ID: fmt.Sprintf("grt-ceiling-%d", i), Role: access.RoleAgentTools, CreatedBy: "prn-sponsor",
			Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-agent"},
		})
	}

	h := new(Handler)
	h.authz = objectAuthorizer{Authorizer: nil, allow: map[identity.Action]string{
		identity.ActionServerReadAccess:    "*",
		identity.ActionNamespaceReadAccess: "team-a",
	}}

	got, err := h.readableCeilingGrants(t.Context(), agentListCaller(), grants)
	if err != nil {
		t.Fatalf("readableCeilingGrants = %v, want no error", err)
	}

	ids := make([]string, 0, len(got))
	for _, g := range got {
		ids = append(ids, g.ID)
	}

	if len(ids) != 2 || ids[0] != "grt-ceiling-0" || ids[1] != "grt-ceiling-1" {
		t.Fatalf("readable ceiling grants = %v, want [grt-ceiling-0 grt-ceiling-1]", ids)
	}
}

// TestReadableCeilingGrantsFailsClosedWithoutTheAuthorizer proves that the
// read check answers an error and no grant when the handler holds no
// authorizer.
func TestReadableCeilingGrantsFailsClosedWithoutTheAuthorizer(t *testing.T) {
	t.Parallel()

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: time.Time{}, Condition: nil, Object: identity.ServerObject(),
		ID: "grt-ceiling", Role: access.RoleAgentToolsRead, CreatedBy: "prn-sponsor",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-agent"},
	}

	got, err := new(Handler).readableCeilingGrants(t.Context(), agentListCaller(), []access.Grant{grant})
	if !errors.Is(err, errNoAccessStore) || got != nil {
		t.Fatalf("readableCeilingGrants without an authorizer = %+v, %v, want errNoAccessStore and no grant", got, err)
	}
}
