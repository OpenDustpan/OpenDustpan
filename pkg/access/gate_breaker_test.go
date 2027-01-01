package access_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// gateBreakerGrant is the grant of a break-gate role to subject.
func gateBreakerGrant(role string, subject access.Subject) access.GrantInput {
	obj := identity.NamespaceObject("acme")
	if role == access.RoleInstallationGateBreaker {
		obj = identity.ServerObject()
	}

	return access.GrantInput{ExpiresAt: nil, Object: obj, Role: role, Subject: subject}
}

// TestGateBreakerRoles proves that each break-glass action of a gate in error
// is in one built-in role that holds nothing else, and that of the built-in
// roles only the site administrator can give it.
func TestGateBreakerRoles(t *testing.T) {
	t.Parallel()

	for action, want := range map[identity.Action]string{
		identity.ActionNamespaceBreakGateError:      access.RoleGateBreaker,
		identity.ActionInstallationBreakGateError:   access.RoleInstallationGateBreaker,
		identity.ActionInstallationGrantGateBreaker: access.RoleSiteAdministrator,
	} {
		var holders []string

		for _, r := range access.BuiltInRoles() {
			if r.Has(action) {
				holders = append(holders, r.ID)
			}
		}

		if !slices.Equal(holders, []string{want}) {
			t.Errorf("the roles that hold %s = %v, want only %s", action, holders, want)
		}
	}

	for _, id := range []string{access.RoleGateBreaker, access.RoleInstallationGateBreaker} {
		if r, ok := access.BuiltInRole(id); !ok || len(r.Actions) != 1 {
			t.Errorf("the role %s holds %v, want one action", id, r.Actions)
		}
	}
}

// TestSiteAdministratorGivesAndTakesTheBreakGlass proves that a site
// administrator, who does not hold the break-glass actions, gives each role,
// takes it away, and can disable its holder.
func TestSiteAdministratorGivesAndTakesTheBreakGlass(t *testing.T) {
	t.Parallel()

	for _, role := range []string{access.RoleGateBreaker, access.RoleInstallationGateBreaker} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			site := f.person(t, "site")
			f.person(t, "target")
			f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())

			g, err := f.svc.Grant(t.Context(), testEntry(), site, gateBreakerGrant(role, prn("target")))
			if err != nil {
				t.Fatalf("grant by a site administrator: %v", err)
			}

			if err := f.svc.CheckPrincipalGrants(t.Context(), site, prn("target").ID); err != nil {
				t.Errorf("check before the holder is disabled: %v", err)
			}

			if _, err := f.svc.RevokeByID(t.Context(), testEntry(), site, g.ID); err != nil {
				t.Errorf("revoke by a site administrator: %v", err)
			}
		})
	}
}

// TestBreakGlassGrantRefused is the table of callers that must not give or take
// away the break-glass of a gate in error.
func TestBreakGlassGrantRefused(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		holds  string
		role   string
		object identity.Object
	}{
		"a namespace admin": {
			holds: access.RoleAdmin, object: identity.NamespaceObject("acme"), role: access.RoleGateBreaker,
		},
		"an account administrator": {
			holds: access.RoleAccountAdministrator, object: identity.ServerObject(), role: access.RoleGateBreaker,
		},
		"an account administrator, installation role": {
			holds: access.RoleAccountAdministrator, object: identity.ServerObject(),
			role: access.RoleInstallationGateBreaker,
		},
		"an operator": {
			holds: access.RoleInstallationOperator, object: identity.ServerObject(),
			role: access.RoleInstallationGateBreaker,
		},
		"a holder of the namespace pass, installation role": {
			holds: access.RoleGateBreaker, object: identity.NamespaceObject("acme"),
			role: access.RoleInstallationGateBreaker,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			caller := f.person(t, "caller")
			f.person(t, "target")
			f.grant(t, prn("caller"), tc.holds, tc.object)

			in := gateBreakerGrant(tc.role, prn("target"))
			if _, err := f.svc.Grant(t.Context(), testEntry(), caller, in); !errors.Is(err, access.ErrEscalation) {
				t.Errorf("grant = %v, want ErrEscalation", err)
			}

			held, err := f.svc.Grant(t.Context(), testEntry(), admin(), in)
			if err != nil {
				t.Fatalf("grant by the bootstrap administrator: %v", err)
			}

			_, err = f.svc.RevokeByID(t.Context(), testEntry(), caller, held.ID)
			if !errors.Is(err, access.ErrEscalation) {
				t.Errorf("revoke = %v, want ErrEscalation", err)
			}
		})
	}
}

// TestGrantGateBreakerCoversOnlyTheBreakGlass proves that the action that gives
// the break-glass gives no other action: a role with one more action that the
// granter does not hold is refused, and the refusal names that action only.
func TestGrantGateBreakerCoversOnlyTheBreakGlass(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	caller := f.person(t, "caller")
	f.person(t, "target")

	gives := f.customRole(t, identity.ActionInstallationGrantGateBreaker, identity.ActionServerManageAccess,
		identity.ActionNamespaceManageAccess)
	f.grant(t, prn("caller"), gives.ID, identity.ServerObject())

	mixed, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
		Name: "mixed", Description: "",
		Actions: []identity.Action{identity.ActionNamespaceBreakGateError, identity.ActionUnitReadSecrets},
	})
	if err != nil {
		t.Fatalf("create the mixed role: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), caller, gateBreakerGrant(mixed.ID, prn("target")))
	if !errors.Is(err, access.ErrEscalation) || !strings.Contains(err.Error(), string(identity.ActionUnitReadSecrets)) {
		t.Errorf(
			"grant of a role with one more action = %v, want ErrEscalation with %s",
			err,
			identity.ActionUnitReadSecrets,
		)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), caller, gateBreakerGrant(access.RoleGateBreaker, prn("target")))
	if err != nil {
		t.Errorf("grant of the gate breaker = %v, want no error", err)
	}

	// The action to give is no pass: the caller cannot ask for one.
	err = f.authz.Authorize(
		t.Context(),
		caller,
		identity.ActionNamespaceBreakGateError,
		identity.NamespaceObject("acme"),
	)
	if !errors.Is(err, identity.ErrDenied) {
		t.Errorf("break-glass by a person who can only give it = %v, want ErrDenied", err)
	}
}

// TestGrantGateBreakerEndsWithItsGrant proves that a revoke of the right to
// give the break-glass ends it for the next grant and the next revoke.
func TestGrantGateBreakerEndsWithItsGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	caller := f.person(t, "caller")
	f.person(t, "target")
	f.grant(t, prn("caller"), access.RoleAccountAdministrator, identity.ServerObject())

	gives := f.customRole(t, identity.ActionInstallationGrantGateBreaker)

	right, err := f.svc.Grant(t.Context(), testEntry(), admin(), access.GrantInput{
		ExpiresAt: nil, Object: identity.ServerObject(), Role: gives.ID, Subject: prn("caller"),
	})
	if err != nil {
		t.Fatalf("grant the right: %v", err)
	}

	held, err := f.svc.Grant(t.Context(), testEntry(), caller, gateBreakerGrant(access.RoleGateBreaker, prn("target")))
	if err != nil {
		t.Fatalf("grant with the right: %v", err)
	}

	if _, err := f.svc.RevokeByID(t.Context(), testEntry(), admin(), right.ID); err != nil {
		t.Fatalf("revoke the right: %v", err)
	}

	if _, err := f.svc.RevokeByID(t.Context(), testEntry(), caller, held.ID); !errors.Is(err, access.ErrEscalation) {
		t.Errorf("revoke without the right = %v, want ErrEscalation", err)
	}
}

// TestSelfGrantIsMarked proves that the audit entry marks a grant to the
// granter and to a group of the granter, and no other grant.
func TestSelfGrantIsMarked(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	site := f.person(t, "site")
	f.person(t, "target")
	f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())

	for _, tc := range []struct {
		subject access.Subject
		name    string
		want    bool
	}{
		{name: "the granter", subject: prn("site"), want: true},
		{name: "a group of the granter", subject: f.group(t, "breakers", "site"), want: true},
		{name: "another person", subject: prn("target"), want: false},
		{name: "a group without the granter", subject: f.group(t, "others", "target"), want: false},
	} {
		g, err := f.svc.Grant(t.Context(), testEntry(), site, gateBreakerGrant(access.RoleGateBreaker, tc.subject))
		if err != nil {
			t.Fatalf("grant to %s: %v", tc.name, err)
		}

		log, err := f.store.List(t.Context(), "acme", audit.Page{Before: 0, Size: 1})
		if err != nil || len(log.Entries) != 1 || log.Entries[0].Object != access.GrantRef(g) {
			t.Fatalf("the last audit entry = %+v, %v, want the entry of %s", log.Entries, err, access.GrantRef(g))
		}

		entry := log.Entries[0]

		marked := slices.ContainsFunc(entry.Changes, func(c audit.Change) bool {
			return c.Key == "selfGrant" && c.New == "true"
		})
		if marked != tc.want {
			t.Errorf("grant to %s: marked = %t, want %t (%v)", tc.name, marked, tc.want, entry.Changes)
		}
	}
}

// TestReviewRowSelfGranted proves which rows of the access review show a
// self-grant: a row whose principal, or whose member of a group, made the
// grant.
func TestReviewRowSelfGranted(t *testing.T) {
	t.Parallel()

	row := func(kind access.SubjectKind, name, creator, member string) access.ReviewRow {
		var r access.ReviewRow

		r.Grant.Subject = access.Subject{Kind: kind, ID: "id"}
		r.Grant.CreatedBy, r.SubjectName = creator, name

		if member != "" {
			r.Via = new(access.Membership)
			r.Via.PrincipalSubject = member
		}

		return r
	}

	for name, tc := range map[string]struct {
		row  access.ReviewRow
		want bool
	}{
		"own grant":                   {row: row(access.SubjectPrincipal, "alice", "alice", ""), want: true},
		"grant of another person":     {row: row(access.SubjectPrincipal, "alice", "bob", ""), want: false},
		"member who made the grant":   {row: row(access.SubjectGroup, "ops", "alice", "alice"), want: true},
		"another member":              {row: row(access.SubjectGroup, "ops", "alice", "bob"), want: false},
		"group with the creator name": {row: row(access.SubjectGroup, "alice", "alice", ""), want: false},
		"no creator and no name":      {row: row(access.SubjectPrincipal, "", "", ""), want: false},
	} {
		if got := tc.row.SelfGranted(); got != tc.want {
			t.Errorf("%s: SelfGranted = %t, want %t", name, got, tc.want)
		}
	}
}

// TestBreakGlassGrantRefusedAfterARacingRevoke proves the check in the write
// alone: the right to give the break-glass ends after the first check of the
// service and before the write, and the write is refused.
func TestBreakGlassGrantRefusedAfterARacingRevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	caller := f.person(t, "caller")
	f.person(t, "target")
	f.grant(t, prn("caller"), access.RoleAccountAdministrator, identity.ServerObject())

	gives := f.customRole(t, identity.ActionInstallationGrantGateBreaker)
	f.grant(t, prn("caller"), gives.ID, identity.ServerObject())

	svc, _, _ := racingService(t, f, revokeRace(t, f, prn("caller"), gives.ID, identity.ServerObject()))

	_, err := svc.Grant(t.Context(), testEntry(), caller, gateBreakerGrant(access.RoleGateBreaker, prn("target")))
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant after a racing revoke of the right = %v, want ErrEscalation", err)
	}

	assertNoGrants(t, f, prn("target"), identity.NamespaceObject("acme"))
}

// lastRoleChanges returns the changes of the last audit entry, which must be an
// entry of the role with the ID id.
func lastRoleChanges(t *testing.T, f *fixture, id string) map[string]string {
	t.Helper()

	log, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Before: 0, Size: 1})
	if err != nil || len(log.Entries) != 1 || log.Entries[0].Object != access.RoleRef(id) {
		t.Fatalf("the last audit entry = %+v, %v, want the entry of the role", log.Entries, err)
	}

	got := map[string]string{}
	for _, c := range log.Entries[0].Changes {
		got[c.Key] = c.New
	}

	return got
}

// TestRoleUpdateNamesTheActions proves that the audit entry of a role update
// names the actions that it gives and takes away, and marks an update that
// gives an action to its caller.
func TestRoleUpdateNamesTheActions(t *testing.T) {
	t.Parallel()

	for name, holder := range map[string]string{"the caller holds the role": "site", "another person holds it": "target"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			site := f.person(t, "site")
			f.person(t, "target")
			f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())

			role := f.customRole(t, identity.ActionNamespaceRead, identity.ActionUnitRead)
			f.grant(t, prn(holder), role.ID, identity.NamespaceObject("acme"))

			_, err := f.svc.UpdateRole(t.Context(), testEntry(), site, role.ID, access.RoleInput{
				Name: role.Name, Description: "",
				Actions: []identity.Action{identity.ActionNamespaceRead, identity.ActionNamespaceBreakGateError},
			})
			if err != nil {
				t.Fatalf("update by a site administrator: %v", err)
			}

			got := lastRoleChanges(t, f, role.ID)

			want := map[string]string{
				"actionsAdded":   string(identity.ActionNamespaceBreakGateError),
				"actionsRemoved": string(identity.ActionUnitRead),
			}
			if holder == "site" {
				want["selfGrant"] = "true"
			}

			if !maps.Equal(got, want) {
				t.Errorf("changes of the entry = %v, want %v", got, want)
			}
		})
	}
}

// TestBreakGlassInRolesAndGroups proves that the other ways to give the
// break-glass follow the same rule: a custom role with the action, and a new
// member of a group that holds it.
func TestBreakGlassInRolesAndGroups(t *testing.T) {
	t.Parallel()

	for role, allow := range map[string]bool{
		access.RoleSiteAdministrator: true, access.RoleAccountAdministrator: false,
	} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			caller := f.person(t, "caller")
			f.person(t, "target")
			f.grant(t, prn("caller"), role, identity.ServerObject())

			group := f.group(t, "breakers")
			f.grant(t, group, access.RoleGateBreaker, identity.NamespaceObject("acme"))

			_, err := f.svc.CreateRole(t.Context(), testEntry(), caller, access.RoleInput{
				Name: "own", Description: "", Actions: []identity.Action{identity.ActionNamespaceBreakGateError},
			})
			if (err == nil) != allow || (err != nil && !errors.Is(err, access.ErrEscalation)) {
				t.Errorf("a custom role with the action: err = %v, want allowed %t", err, allow)
			}

			_, err = f.principals(t).AddMember(t.Context(), testEntry(), caller, group.ID, prn("target").ID)
			if (err == nil) != allow || (err != nil && !errors.Is(err, access.ErrEscalation)) {
				t.Errorf("a new member of the group: err = %v, want allowed %t", err, allow)
			}
		})
	}
}

// hintCase is a caller and a holder of the break-glass, and the hint that the
// refusal of the caller must carry.
type hintCase struct {
	name string
	// caller holds the actions of the caller on the installation.
	caller []identity.Action
	// target holds the actions that the holder has in one custom role.
	target []identity.Action
	object identity.Object
	want   string
}

// hintCases returns one case for each guard of the hint.
func hintCases() []hintCase {
	acme := identity.NamespaceObject("acme")
	giver := []identity.Action{
		identity.ActionInstallationGrantGateBreaker, identity.ActionNamespaceManageAccess,
		identity.ActionServerManageAccess,
	}
	pass := []identity.Action{identity.ActionNamespaceBreakGateError}

	return []hintCase{
		{
			name: "a grant on a namespace", caller: giver, target: pass, object: acme,
			want: `, which gives namespace:break-gate-error on "acme" first, then try again`,
		},
		{
			name: "a grant on the installation", caller: giver,
			target: []identity.Action{identity.ActionInstallationBreakGateError}, object: identity.ServerObject(),
			want: ", which gives installation:break-gate-error on the installation first, then try again",
		},
		{
			name: "one more missing action", caller: giver, object: acme, want: "",
			target: []identity.Action{identity.ActionNamespaceBreakGateError, identity.ActionUnitReadSecrets},
		},
		{
			name: "no right to take it away", target: pass, object: acme, want: "",
			caller: []identity.Action{identity.ActionNamespaceManageAccess, identity.ActionServerManageAccess},
		},
		{
			name: "no access management on the object", target: pass, object: acme, want: "",
			caller: []identity.Action{identity.ActionInstallationGrantGateBreaker},
		},
		{
			name: "nothing missing", caller: giver,
			target: []identity.Action{identity.ActionNamespaceManageAccess}, object: acme, want: "",
		},
	}
}

// hintFor returns the hint of a refusal of the caller who does not cover the
// holder, and fails when the refusal changes in another way.
func hintFor(t *testing.T, holder, target access.Reach, missing []access.HeldAction) string {
	t.Helper()

	got := access.WithBreakGlassHint(t.Context(), access.ErrEscalation, holder, target, missing)
	if !errors.Is(got, access.ErrEscalation) || got.Error() != access.ErrEscalation.Error() {
		t.Errorf("the refusal = %v, want the same text and sentinel", got)
	}

	return access.BreakGlassHint(got)
}

// mustReach returns the reach of the principal with the subject.
func mustReach(t *testing.T, cfg access.ReachConfig, subject string) access.Reach {
	t.Helper()

	r, err := access.ReachOf(t.Context(), cfg, prn(subject).ID)
	if err != nil {
		t.Fatalf("reach of %s: %v", subject, err)
	}

	return r
}

// mustTargetReach returns the reach that a change gives the principal with the
// subject.
func mustTargetReach(t *testing.T, cfg access.ReachConfig, subject string) access.Reach {
	t.Helper()

	r, err := access.TargetReachOf(t.Context(), cfg, prn(subject).ID)
	if err != nil {
		t.Fatalf("target reach of %s: %v", subject, err)
	}

	return r
}

// mustMissing returns the actions of target that holder does not hold.
func mustMissing(t *testing.T, holder, target access.Reach) []access.HeldAction {
	t.Helper()

	missing, err := holder.Missing(t.Context(), target)
	if err != nil {
		t.Fatalf("missing actions: %v", err)
	}

	return missing
}

// onlyGrant returns the one grant of the subject.
func onlyGrant(t *testing.T, f *fixture, subject access.Subject) access.Grant {
	t.Helper()

	grants, err := f.store.GrantsOf(t.Context(), subject)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants of %s = %+v, %v, want one", subject.String(), grants, err)
	}

	return grants[0]
}

// TestBreakGlassHint proves who reads which grant to revoke: only a caller who
// can give and take away the break-glass, who manages the access of the object,
// and who misses no other action.
func TestBreakGlassHint(t *testing.T) {
	t.Parallel()

	for _, tc := range hintCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.person(t, "caller")
			f.person(t, "target")
			f.grant(t, prn("caller"), f.customRole(t, tc.caller...).ID, identity.ServerObject())

			holds, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
				Name: "holds", Description: "", Actions: tc.target,
			})
			if err != nil {
				t.Fatalf("create the role of the target: %v", err)
			}

			f.grant(t, prn("target"), holds.ID, tc.object)

			holder, target := mustReach(t, f.reach(), "caller"), mustTargetReach(t, f.reach(), "target")

			want := tc.want
			if want != "" {
				want = fmt.Sprintf("revoke the grant %q", onlyGrant(t, f, prn("target")).ID) + want
			}

			if hint := hintFor(t, holder, target, mustMissing(t, holder, target)); hint != want {
				t.Errorf("hint = %q, want %q", hint, want)
			}
		})
	}
}

// TestBreakGlassHintNeedsAnOwnRight proves that a caller who has the rights of a
// site administrator only as a service principal reads no grant: the caller
// cannot revoke it as themself.
func TestBreakGlassHintNeedsAnOwnRight(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "caller")
	f.person(t, "target")
	f.installationService(t, "prn-svc", "svc")
	f.grant(t, prn("svc"), access.RoleSiteAdministrator, identity.ServerObject())
	f.grant(t, prn("caller"), access.RoleTokenManager, identity.PrincipalObject("prn-svc"))
	f.grant(t, prn("target"), access.RoleGateBreaker, identity.NamespaceObject("acme"))

	holder, target := mustReach(t, f.reach(), "caller"), mustTargetReach(t, f.reach(), "target")

	if hint := hintFor(t, holder, target, mustMissing(t, holder, target)); hint != "" {
		t.Errorf("hint for an act-as caller = %q, want none", hint)
	}
}

// TestBreakGlassHintBounds proves the edges of the hint: no refusal stays no
// refusal, an object of no kind gives no hint, and a long list is cut.
func TestBreakGlassHintBounds(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "caller")
	f.person(t, "target")
	f.grant(t, prn("caller"), access.RoleSiteAdministrator, identity.ServerObject())

	for i := range 7 {
		ns := namespace.Name(fmt.Sprintf("many-%d", i))
		f.namespace(t, ns)
		f.grant(t, prn("target"), access.RoleGateBreaker, identity.NamespaceObject(ns))
	}

	holder, target := mustReach(t, f.reach(), "caller"), mustTargetReach(t, f.reach(), "target")
	missing := mustMissing(t, holder, target)

	if err := access.WithBreakGlassHint(t.Context(), nil, holder, target, missing); err != nil {
		t.Errorf("a hint with no refusal = %v, want no error", err)
	}

	hint := hintFor(t, holder, target, missing)
	if strings.Count(hint, "the grant ") != 5 || !strings.HasSuffix(hint, ", and 2 more first, then try again") {
		t.Errorf("hint for 7 grants = %q, want 5 grants and the number of the others", hint)
	}

	unknown := access.HeldAction{Action: identity.ActionNamespaceBreakGateError, Object: identity.CallerObject()}
	if got := hintFor(t, holder, target, append(missing, unknown)); got != "" {
		t.Errorf("hint with an object of no kind = %q, want none", got)
	}
}
