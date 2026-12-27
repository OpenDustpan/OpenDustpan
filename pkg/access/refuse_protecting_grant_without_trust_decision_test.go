package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/access/accesstest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

var errDecisionFresh = errors.New("access test: fresh step refused")

// siteAdmin is the bootstrap administrator.
func siteAdmin() identity.Principal {
	var p identity.Principal

	p.Subject, p.Admin = "admin", true

	return p
}

// decisions returns the service of f with a fresh step guard. A guard that
// requires a step refuses each one.
func decisions(t *testing.T, f *fixture, required bool) *access.Service {
	t.Helper()

	guard, err := freshstep.NewGuard(freshstep.PolicyFunc(func(context.Context) bool { return required }),
		func(context.Context, string) error { return errDecisionFresh })
	if err != nil {
		t.Fatalf("fresh step guard: %v", err)
	}

	return f.svc.WithTrustDecisions(guard)
}

// providerMember adds the person bob to the group as the identity provider
// does.
func (f *fixture) providerMember(t *testing.T, group access.Subject, state principal.MembershipState) {
	t.Helper()

	f.person(t, "bob")
	f.addMember(t, principal.Membership{
		AddedAt: time.Unix(0, 0), SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: "prn-bob",
		Source: principal.MembershipSourceClaim, SourceID: "corp", State: state, Pinned: false,
	})
}

// localMember adds the principal to the group as a person does.
func (f *fixture) localMember(t *testing.T, group access.Subject, principalID string) {
	t.Helper()

	f.addMember(t, principal.Membership{
		AddedAt: time.Unix(0, 0), SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: principalID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	})
}

// addMember writes the membership m with no check.
func (f *fixture) addMember(t *testing.T, m principal.Membership) {
	t.Helper()

	if m.State == principal.MembershipStateSuspended {
		m.SuspendedAt = time.Unix(1, 0)
	}

	allow := func(context.Context, principal.GroupReads) error { return nil }
	change := storetest.ServerChange(time.Unix(0, 0), "group:"+m.GroupID)

	if err := f.store.AddMember(t.Context(), m, change, allow, nil); err != nil {
		t.Fatalf("add a member: %v", err)
	}
}

// trust marks the group as trusted, with no check.
func (f *fixture) trust(t *testing.T, group access.Subject) {
	t.Helper()

	trust, err := principal.NewGroupTrust("ann", time.Unix(1, 0))
	if err != nil {
		t.Fatalf("new trust: %v", err)
	}

	allow := func(context.Context, principal.GroupReads) error { return nil }
	change := storetest.ServerChange(time.Unix(1, 0), "group:"+group.ID)

	if err := f.store.SetGroupTrust(t.Context(), group.ID, trust, change, allow); err != nil {
		t.Fatalf("set the trust: %v", err)
	}
}

// holds reports whether the group holds the role.
func (f *fixture) holds(t *testing.T, group access.Subject, role string) bool {
	t.Helper()

	grants, err := f.store.GrantsOf(t.Context(), group)
	if err != nil {
		t.Fatalf("read the grants: %v", err)
	}

	for i := range grants {
		if grants[i].Role == role {
			return true
		}
	}

	return false
}

// memberAndProfileGrant gives the group a member of the identity provider and a
// grant on a profile.
func memberAndProfileGrant(t *testing.T, f *fixture, g access.Subject) {
	t.Helper()
	f.providerMember(t, g, principal.MembershipStateActive)
	f.grant(t, g, access.RoleViewer, profileObject(t, "acme", "prf-aws"))
}

func grantTo(group access.Subject, role string, obj identity.Object) access.GrantInput {
	return access.GrantInput{ExpiresAt: nil, Object: obj, Role: role, Subject: group}
}

// TestProtectingGrantNeedsATrustDecision is the table of the grants with no
// decision. A refused grant stores nothing.
func TestProtectingGrantNeedsATrustDecision(t *testing.T) {
	t.Parallel()

	operator, viewer := access.RoleInstallationOperator, access.RoleViewer

	for _, tc := range []struct {
		setup func(t *testing.T, f *fixture, g access.Subject)
		name  string
		role  string
		obj   identity.Object
		want  error
	}{
		{
			name: "a member of the identity provider", role: operator, obj: identity.ServerObject(),
			want: access.ErrNoTrustDecision,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.providerMember(t, g, principal.MembershipStateActive)
			},
		},
		{
			// The role manages the access of each namespace, so it protects the
			// group, and the same role in one namespace does not.
			name: "a namespace administration role on the installation", role: access.RoleNamespaceAdmin,
			obj: identity.ServerObject(), want: access.ErrNoTrustDecision,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.providerMember(t, g, principal.MembershipStateActive)
			},
		},
		{
			// A data role on the installation protects its group too, except a
			// role with only the data actions of viewer and auditor.
			name: "a data role on the installation", role: access.RoleWriter, obj: identity.ServerObject(),
			want: access.ErrNoTrustDecision,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.providerMember(t, g, principal.MembershipStateActive)
			},
		},
		{
			name: "a suspended member of the identity provider", role: operator, obj: identity.ServerObject(),
			want: access.ErrNoTrustDecision,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.providerMember(t, g, principal.MembershipStateSuspended)
			},
		},
		{
			name: "a trusted group with no member", role: operator, obj: identity.ServerObject(),
			want: access.ErrNoTrustDecision,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.trust(t, g)
			},
		},
		{
			name: "a trusted group that is protected", role: viewer, obj: identity.ServerObject(),
			want: access.ErrNoTrustDecision,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.grant(t, g, operator, identity.ServerObject())
				f.trust(t, g)
			},
		},
		{
			name: "a local member only", role: operator, obj: identity.ServerObject(), want: nil,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.person(t, "carl")
				f.localMember(t, g, "prn-carl")
			},
		},
		{
			name: "a grant that does not protect", role: viewer, obj: identity.ServerObject(), want: nil,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.providerMember(t, g, principal.MembershipStateActive)
			},
		},
		{
			name: "a group that is protected already", role: viewer, obj: identity.ServerObject(), want: nil,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.grant(t, g, operator, identity.ServerObject())
				f.providerMember(t, g, principal.MembershipStateActive)
			},
		},
		{
			name: "a protecting grant to a group with a grant on a profile", role: operator,
			obj: identity.ServerObject(), want: access.ErrNoTrustDecision, setup: memberAndProfileGrant,
		},
		{
			name: "a grant that does not protect to a group with a grant on a profile", role: viewer,
			obj: identity.ServerObject(), want: nil, setup: memberAndProfileGrant,
		},
		{
			name: "a grant in a namespace to a trusted group that is protected", role: access.RoleNamespaceAdmin,
			obj: identity.NamespaceObject("acme"), want: nil,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.grant(t, g, operator, identity.ServerObject())
				f.trust(t, g)
			},
		},
		{
			name: "a grant in a namespace", role: access.RoleNamespaceAdmin, obj: identity.NamespaceObject("acme"),
			want: nil,
			setup: func(t *testing.T, f *fixture, g access.Subject) {
				t.Helper()
				f.providerMember(t, g, principal.MembershipStateActive)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			g := f.group(t, "ops")
			tc.setup(t, f, g)

			before := f.holds(t, g, tc.role)

			_, err := decisions(t, f, false).Grant(t.Context(), testEntry(), siteAdmin(), grantTo(g, tc.role, tc.obj))
			if !errors.Is(err, tc.want) {
				t.Fatalf("grant: err = %v, want %v", err, tc.want)
			}

			if got := f.holds(t, g, tc.role); !before && got != (tc.want == nil) {
				t.Fatalf("the group holds the role = %t after err %v", got, err)
			}
		})
	}
}

// TestGrantWithATrustDecision proves that the grant and the decision commit
// together, and that the decision writes its own entry on the group.
func TestGrantWithATrustDecision(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		trusted, decide bool
	}{
		{"trust", false, true},
		{"trust again", true, true},
		{"do not trust", false, false},
		{"end the trust", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			g := f.group(t, "ops")
			f.providerMember(t, g, principal.MembershipStateActive)

			if tc.trusted {
				f.trust(t, g)
			}

			in := grantTo(g, access.RoleInstallationOperator, identity.ServerObject())

			_, err := decisions(t, f, false).GrantWithTrust(t.Context(), testEntry(), siteAdmin(), in, &tc.decide)
			if err != nil {
				t.Fatalf("grant with a decision: %v", err)
			}

			if trusted := isTrusted(t, f, g.ID); trusted != tc.decide {
				t.Fatalf("trusted = %t, want %t", trusted, tc.decide)
			}

			checkDecided(t, f, g)
		})
	}
}

// checkDecided fails unless the group holds the operator role, has one entry of
// the decision and keeps its member.
func checkDecided(t *testing.T, f *fixture, g access.Subject) {
	t.Helper()

	if !f.holds(t, g, access.RoleInstallationOperator) {
		t.Fatal("the group does not hold the role")
	}

	if n := trustEntries(t, f, g); n != 1 {
		t.Fatalf("entries of the decision = %d, want 1", n)
	}

	group, err := f.store.GetGroup(t.Context(), g.ID)
	if err != nil || group.MemberCount != 1 {
		t.Fatalf("members = %d, %v; want the member to stay", group.MemberCount, err)
	}
}

// trustEntries counts the entries of server:manage-sign-in on the group.
func trustEntries(t *testing.T, f *fixture, g access.Subject) int {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("read the audit log: %v", err)
	}

	n, entries := 0, listing.Entries

	for i := range entries {
		if entries[i].Action == string(identity.ActionServerManageSignIn) &&
			entries[i].Object == principal.GroupRef(g.ID) {
			n++
		}
	}

	return n
}

// decisionCase is one decision of a caller that may grant the operator role.
type decisionCase struct {
	name string
	// signIn gives the caller server:manage-sign-in.
	signIn bool
	// wider gives the group a role that the caller does not cover.
	wider bool
	// profile gives the group a grant on a profile, which the caller covers.
	profile bool
	// stale refuses the fresh step.
	stale bool
	// noGuard gives the service no fresh step guard.
	noGuard         bool
	trusted, decide bool
	allow           bool
}

// TestTrustDecisionNeedsTheRightsOfATrustChange is the table of the decisions of
// a caller that may grant the role. A refusal stores no grant and keeps the
// trust.
func TestTrustDecisionNeedsTheRightsOfATrustChange(t *testing.T) {
	t.Parallel()

	none := decisionCase{
		name:    "",
		signIn:  true,
		wider:   false,
		profile: false,
		stale:   false,
		noGuard: false,
		trusted: false,
		decide:  true,
		allow:   false,
	}
	with := func(name string, change func(tc *decisionCase)) decisionCase {
		tc := none
		tc.name = name
		change(&tc)

		return tc
	}

	for _, tc := range []decisionCase{
		with("the rights of a trust change", func(tc *decisionCase) { tc.allow = true }),
		with("the rights of a trust change for a group with a grant on a profile", func(tc *decisionCase) {
			tc.profile, tc.allow = true, true
		}),
		with("trust without the action", func(tc *decisionCase) { tc.signIn = false }),
		with("end the trust without the action", func(tc *decisionCase) {
			tc.signIn, tc.trusted, tc.decide = false, true, false
		}),
		with("keep a group with no trust without the action", func(tc *decisionCase) {
			tc.signIn, tc.decide, tc.allow = false, false, true
		}),
		with("trust a group that holds more", func(tc *decisionCase) { tc.wider = true }),
		with("end the trust of a group that holds more", func(tc *decisionCase) {
			tc.wider, tc.trusted, tc.decide = true, true, false
		}),
		with("a stale step", func(tc *decisionCase) { tc.stale = true }),
		with("a stale step for a decision that changes nothing", func(tc *decisionCase) {
			tc.stale, tc.decide = true, false
		}),
		with("no fresh step guard", func(tc *decisionCase) { tc.noGuard = true }),
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkDecision(t, &tc)
		})
	}
}

func checkDecision(t *testing.T, tc *decisionCase) {
	t.Helper()

	operator := access.RoleInstallationOperator
	f := newFixture(t)
	g := f.group(t, "ops")
	f.providerMember(t, g, principal.MembershipStateActive)

	if tc.trusted {
		f.trust(t, g)
	}

	if tc.wider {
		f.grant(t, g, access.RoleAccountAdministrator, identity.ServerObject())
	}

	actions := []identity.Action{identity.ActionServerManageAccess}
	if tc.signIn {
		actions = append(actions, identity.ActionServerManageSignIn)
	}

	caller := f.person(t, "mia")
	f.grant(t, prn("mia"), f.customRole(t, actions...).ID, identity.ServerObject())
	f.grant(t, prn("mia"), operator, identity.ServerObject())

	if tc.profile {
		f.grant(t, g, access.RoleViewer, profileObject(t, "acme", "prf-aws"))
		f.grant(t, prn("mia"), access.RoleViewer, identity.NamespaceObject("acme"))
	}

	svc := decisions(t, f, tc.stale)
	if tc.noGuard {
		svc = f.svc
	}

	in := grantTo(g, operator, identity.ServerObject())

	_, err := svc.GrantWithTrust(t.Context(), testEntry(), caller, in, &tc.decide)
	if (err == nil) != tc.allow || f.holds(t, g, operator) != tc.allow {
		t.Fatalf("err = %v, the group holds the role = %t; want allowed = %t", err, f.holds(t, g, operator), tc.allow)
	}

	want := tc.trusted
	if tc.allow {
		want = tc.decide
	}

	if isTrusted(t, f, g.ID) != want {
		t.Fatalf("trusted = %t, want %t", !want, want)
	}
}

// noTrustWrites is a store that fails the test on a write with a decision.
type noTrustWrites struct {
	access.Store

	t *testing.T
}

func (s noTrustWrites) CreateGrantWithTrust(
	context.Context, access.Grant, access.TrustDecision, audit.Entry, access.GrantCheck,
) error {
	s.t.Error("the service sent a decision that no write can apply to the store")

	return nil
}

// TestTrustDecisionOnlyForAGroupOfTheInstallation proves that the service refuses
// a decision that no write can apply, and does not leave it to the store.
func TestTrustDecisionOnlyForAGroupOfTheInstallation(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	g := f.group(t, "ops")
	f.person(t, "bob")

	yes := true
	f.svc = f.serviceOverGrantStore(t, noTrustWrites{Store: f.store, t: t})
	svc := decisions(t, f, false)

	for _, in := range []access.GrantInput{
		grantTo(prn("bob"), access.RoleViewer, identity.ServerObject()),
		grantTo(g, access.RoleViewer, identity.NamespaceObject("acme")),
	} {
		_, err := svc.GrantWithTrust(t.Context(), testEntry(), siteAdmin(), in, &yes)
		if !errors.Is(err, access.ErrInvalid) {
			t.Errorf("decision on %s for %s: err = %v, want ErrInvalid", in.Object.String(), in.Subject.String(), err)
		}
	}
}

// raceGrantStore runs race after every check before the write of a grant and
// before its transaction.
type raceGrantStore struct {
	access.Store

	race func()
}

func (s raceGrantStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	s.race()

	return s.Store.CreateGrant(ctx, g, fence, e, check)
}

// TestTrustDecisionIsCheckedInTheWrite proves that a member that the identity
// provider adds just before the write counts.
func TestTrustDecisionIsCheckedInTheWrite(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	g := f.group(t, "ops")
	svc := f.serviceOverGrantStore(t, raceGrantStore{Store: f.store, race: func() {
		f.providerMember(t, g, principal.MembershipStateActive)
	}})

	in := grantTo(g, access.RoleInstallationOperator, identity.ServerObject())
	if _, err := svc.Grant(t.Context(), testEntry(), siteAdmin(), in); !errors.Is(err, access.ErrNoTrustDecision) {
		t.Fatalf("err = %v, want ErrNoTrustDecision", err)
	}

	if f.holds(t, g, in.Role) {
		t.Fatal("a refused grant is stored")
	}
}

// TestTrustDecisionCoversTheNewGrant proves that the check of a decision counts
// the role that the grant gives, with no help from the escalation check. A caller
// that is a member of the group does not hold that role yet.
func TestTrustDecisionCoversTheNewGrant(t *testing.T) {
	t.Parallel()

	for name, setup := range map[string]func(t *testing.T, f *fixture, g access.Subject, callerID string){
		"a caller outside the group": func(*testing.T, *fixture, access.Subject, string) {},
		"a member of the group": func(t *testing.T, f *fixture, g access.Subject, callerID string) {
			t.Helper()
			f.localMember(t, g, callerID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkCoversTheNewGrant(t, setup)
		})
	}
}

func checkCoversTheNewGrant(
	t *testing.T, setup func(t *testing.T, f *fixture, g access.Subject, callerID string),
) {
	t.Helper()

	f := newFixture(t)
	group := f.group(t, "ops")
	caller, _ := f.signInManager(t)

	m, err := f.store.GetPrincipalBySubject(t.Context(), caller.Subject)
	if err != nil {
		t.Fatalf("read the caller: %v", err)
	}

	setup(t, f, group, m.ID)

	at, yes := time.Unix(1, 0), true

	trust, err := principal.NewGroupTrust("mia", at)
	if err != nil {
		t.Fatalf("new trust: %v", err)
	}

	g := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: accesstest.GrantID("new"),
		Role: access.RoleInstallationOperator, CreatedBy: "mia", Subject: group,
	}

	err = f.store.CreateGrantWithTrust(t.Context(), g,
		access.TrustDecision{Trust: trust, Entry: storetest.ServerChange(at, principal.GroupRef(group.ID))},
		storetest.ServerChange(at, access.GrantRef(g)),
		f.svc.TrustDecisionCheckForTest(t.Context(), caller, g, &yes))
	if !isRefusal(err) {
		t.Fatalf("err = %v, want ErrDenied or ErrEscalation", err)
	}
}

// TestTrustDecisionAndADisabledPrincipal proves that a decision to trust counts
// a disabled service principal that the group acts as, because an enable makes
// the reach larger again. The end of a trust does not count it, as in the change
// of the trust alone.
func TestTrustDecisionAndADisabledPrincipal(t *testing.T) {
	t.Parallel()

	for name, decide := range map[string]bool{"trust": true, "end the trust": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			g := f.group(t, "ops")
			caller, _ := f.signInManager(t)
			f.grant(t, prn("mia"), access.RoleAccountAdministrator, identity.ServerObject())
			f.installationService(t, "prn-svc-ops", "svc-ops")
			f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
			f.grant(t, g, access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))
			f.trust(t, g)
			f.disableService(t, "prn-svc-ops")

			in := grantTo(g, access.RoleViewer, identity.ServerObject())

			_, err := decisions(t, f, false).GrantWithTrust(t.Context(), testEntry(), caller, in, &decide)
			if errors.Is(err, access.ErrTrustDecisionDenied) != decide || (err != nil) != decide {
				t.Fatalf("decide %t: err = %v, want refused = %t", decide, err, decide)
			}

			if isTrusted(t, f, g.ID) != decide {
				t.Fatalf("the group is trusted = %t, want %t", isTrusted(t, f, g.ID), decide)
			}
		})
	}
}

// TestTrustDecisionCheckFailsClosed proves that the check refuses when the store
// gives reads that cannot answer the reach.
func TestTrustDecisionCheckFailsClosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	var g access.Grant

	g.Subject, g.Object = f.group(t, "ops"), identity.ServerObject()

	err := f.svc.TrustDecisionCheckForTest(t.Context(), siteAdmin(), g, nil)(t.Context(), nil)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}
}

var errReadInWrite = errors.New("access test: read failed: driver detail")

// brokenReads are the reads of a write with one read that fails.
type brokenReads struct {
	access.ReachReads

	trustErr, grantsErr, callerErr error
}

func (r brokenReads) GrantsOn(
	ctx context.Context, subjects []access.Subject, objects []identity.Object,
) ([]access.Grant, error) {
	if r.callerErr != nil {
		return nil, r.callerErr
	}

	return r.ReachReads.GrantsOn(ctx, subjects, objects)
}

func (r brokenReads) GroupTrustState(ctx context.Context, groupID string) (principal.GroupTrust, bool, error) {
	if r.trustErr != nil {
		return principal.GroupTrust{}, false, r.trustErr
	}

	return r.ReachReads.GroupTrustState(ctx, groupID)
}

func (r brokenReads) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	if r.grantsErr != nil {
		return nil, r.grantsErr
	}

	return r.ReachReads.GrantsOf(ctx, subject)
}

// brokenGrant grants a protecting role to group as granter with decision, in a
// write whose reads fail as broken says. It returns the error of the write, and
// fails when the write stored the grant.
func (f *fixture) brokenGrant(
	t *testing.T, granter identity.Principal, group access.Subject, broken brokenReads, decision *bool,
) error {
	t.Helper()

	at := time.Unix(1, 0)
	g := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: accesstest.GrantID("new"),
		Role: access.RoleInstallationOperator, CreatedBy: granter.Subject, Subject: group,
	}
	check := f.svc.TrustDecisionCheckForTest(t.Context(), granter, g, decision)
	fence, e := storetest.GrantWrite(t, f.store, g.Object, at, access.GrantRef(g))

	err := f.store.CreateGrant(t.Context(), g, fence, e, func(ctx context.Context, r access.GrantReads) error {
		reads, ok := r.(access.ReachReads)
		if !ok {
			t.Error("the reads do not implement access.ReachReads")

			return errReadInWrite
		}

		broken.ReachReads = reads

		return check(ctx, broken)
	})

	if f.holds(t, group, g.Role) {
		t.Fatal("a refused grant is stored")
	}

	return err
}

// TestAFailedReadRefusesAGrantWithNoDecision proves that the check refuses when
// it cannot read the trust or the protection of the group, and that it does not
// say that the caller holds too little.
func TestAFailedReadRefusesAGrantWithNoDecision(t *testing.T) {
	t.Parallel()

	for name, broken := range map[string]brokenReads{
		"the trust":      {ReachReads: nil, trustErr: errReadInWrite, grantsErr: nil, callerErr: nil},
		"the protection": {ReachReads: nil, trustErr: nil, grantsErr: errReadInWrite, callerErr: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			f.providerMember(t, group, principal.MembershipStateActive)

			err := f.brokenGrant(t, siteAdmin(), group, broken, nil)
			if !errors.Is(err, access.ErrProtectionUnreadable) || !errors.Is(err, identity.ErrDenied) ||
				errors.Is(err, access.ErrEscalation) {
				t.Fatalf("err = %v, want ErrProtectionUnreadable and ErrDenied, and not ErrEscalation", err)
			}
		})
	}
}

// TestAFailedReadOfTheCallerIsNoRefusedDecision proves that a decision is
// refused when the server cannot read the rights of the caller, and that the
// error does not say that the caller lacks a right.
func TestAFailedReadOfTheCallerIsNoRefusedDecision(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	caller, _ := f.signInManager(t)
	group := f.group(t, "ops")
	yes := true

	err := f.brokenGrant(
		t, caller, group, brokenReads{ReachReads: nil, trustErr: nil, grantsErr: nil, callerErr: errReadInWrite}, &yes,
	)
	if !errors.Is(err, errReadInWrite) || errors.Is(err, access.ErrTrustDecisionDenied) {
		t.Fatalf("err = %v, want the failed read and not ErrTrustDecisionDenied", err)
	}
}
