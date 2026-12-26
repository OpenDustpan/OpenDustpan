package accesstest

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// seedDisabledChain stores the chain "prn-a" acts as "prn-b" acts as "prn-c".
// "prn-b" is disabled, and "prn-c" is an operator of the installation. The
// group "grp-a" and the person "prn-holder" act as "prn-a".
func seedDisabledChain(t *testing.T, rs reachStore) access.Subject {
	t.Helper()

	mustCreatePerson(t, rs, "prn-holder", "holder")

	for _, id := range []string{"a", "b", "c"} {
		mustCreateService(t, rs, "prn-"+id, "svc-"+id)
	}

	group := mustCreateMemberGroup(t, rs, "grp-a", "grp-a", "prn-holder")
	edge := func(id string, from access.Subject, to string) {
		mustCreateGrant(t, rs, newGrant(id, from, access.RoleTokenManager, identity.PrincipalObject(to)))
	}
	edge("grt-group", group, "prn-a")
	edge("grt-holder", principalSubject("prn-holder"), "prn-a")
	edge("grt-a", principalSubject("prn-a"), "prn-b")
	edge("grt-b", principalSubject("prn-b"), "prn-c")
	mustCreateGrant(t, rs, newGrant(
		"grt-c", principalSubject("prn-c"), access.RoleInstallationOperator, identity.ServerObject(),
	))

	if err := rs.DisablePrincipal(t.Context(), "prn-b", entry()); err != nil {
		t.Fatalf("disable prn-b: %v", err)
	}

	return group
}

// testTargetReachDisabledChain checks that a target reach counts a disabled
// principal in the middle of a chain, and that the reach of a caller does not.
func testTargetReachDisabledChain(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	group := seedDisabledChain(t, rs)
	server := identity.ServerObject()

	groupTarget := groupReachOf(t, rs, group.ID)
	batch, err := access.GroupReaches(t.Context(), reachConfig(rs), []string{group.ID})
	if err != nil {
		t.Fatalf("group reaches: %v", err)
	}

	// The batch must read the target subjects when the port has them.
	writeConfig := reachConfig(rs)
	writeConfig.Callers = writeCallers{Callers: rs, disabled: "svc-b"}

	writeBatch, err := access.GroupReaches(t.Context(), writeConfig, []string{group.ID})
	if err != nil {
		t.Fatalf("group reaches with the callers of a write: %v", err)
	}

	targets := map[string]access.Reach{
		"principal": targetReachOf(t, rs, "prn-a"), "disabled root": targetReachOf(t, rs, "prn-b"),
		"group": groupTarget, "group batch": batch[group.ID], "group batch in a write": writeBatch[group.ID],
	}
	backup := []access.HeldAction{{Action: identity.ActionServerBackup, Object: server}}

	for name, target := range targets {
		if !targetGives(t, target, identity.ActionServerBackup, server) {
			t.Errorf("%s: the target does not count the grant behind the disabled principal", name)
		}

		if got := target.DisabledBehind(backup); !slices.Equal(got, []string{"prn-b"}) {
			t.Errorf("%s: disabled principals = %v, want [prn-b]", name, got)
		}

		if reachCovers(t, reachOf(t, rs, "prn-holder"), target) {
			t.Errorf("%s: a caller covers the target through a disabled principal", name)
		}
	}

	for _, id := range []string{"prn-a", "prn-holder"} {
		if reachHas(t, reachOf(t, rs, id), identity.ActionServerBackup, server) {
			t.Errorf("the caller %s gains an action through a disabled principal", id)
		}
	}

	if !protectedOf(t, reachConfig(rs), group.ID) {
		t.Error("the group is not protected, want protected")
	}

	cause := causeOfReach(t, groupTarget)
	if got := groupTarget.DisabledPrincipals(); !slices.Equal(got, []string{"prn-b"}) ||
		cause.called != 1 {
		t.Errorf("disabled principals = %v, cause calls = %d, want [prn-b] and 1", got, cause.called)
	}
}

// testTargetReachDisabledDataRole checks that a data role on the installation
// protects a group that reaches the role only through a disabled principal.
func testTargetReachDisabledDataRole(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	server := identity.ServerObject()

	mustCreatePerson(t, rs, "prn-member", "member")
	mustCreateService(t, rs, "prn-writer", "svc-writer")

	group := mustCreateMemberGroup(t, rs, "grp-writer", "grp-writer", "prn-member")
	mustCreateGrant(t, rs, newGrant("grt-act", group, access.RoleTokenManager, identity.PrincipalObject("prn-writer")))
	mustCreateGrant(t, rs, newGrant("grt-data", principalSubject("prn-writer"), access.RoleWriter, server))

	if err := rs.DisablePrincipal(t.Context(), "prn-writer", entry()); err != nil {
		t.Fatalf("disable prn-writer: %v", err)
	}

	if !protectedOf(t, reachConfig(rs), group.ID) {
		t.Error("the group is not protected, want protected by the data role")
	}
}

// testTargetReachDisabledBot checks that a target reach counts a disabled
// service principal that an edge on a namespace reaches, and that the reach of
// a caller does not.
func testTargetReachDisabledBot(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	bot := identity.PrincipalObject("prn-bot")
	acme := identity.NamespaceObject("acme")

	manager := newRole("rol-bots", "bots", identity.ActionNamespaceManagePrincipalTokens)
	mustCreateRole(t, rs, manager)
	mustCreateService(t, rs, "prn-a", "svc-a")
	mustCreateBot(t, rs, "prn-bot", "acme-bot", "acme")
	mustCreateGrant(t, rs, newGrant("grt-a", principalSubject("prn-a"), manager.ID, acme))
	mustCreateGrant(t, rs, newGrant("grt-bot", principalSubject("prn-bot"), access.RoleViewer, acme))

	if !reachHas(t, reachOf(t, rs, "prn-a"), identity.ActionPrincipalManageTokens, bot) {
		t.Fatal("the fixture gives no edge on the namespace")
	}

	rec, err := rs.GetPrincipal(t.Context(), "prn-bot")
	if err != nil {
		t.Fatalf("get prn-bot: %v", err)
	}

	rec.DisabledAt = at(3)

	cfg := reachConfig(rs)
	cfg.Principals = disabledBot{PrincipalNamespaces: rs, rec: rec}

	checkListedDisabledBot(t, rs, rec)

	caller, err := access.ReachOf(t.Context(), cfg, "prn-a")
	if err != nil {
		t.Fatalf("reach: %v", err)
	}

	target, err := access.TargetReachOf(t.Context(), cfg, "prn-a")
	if err != nil {
		t.Fatalf("target reach: %v", err)
	}

	given := []access.HeldAction{
		{Action: identity.ActionPrincipalManageTokens, Object: bot},
		{Action: identity.ActionNamespaceRead, Object: acme},
	}

	for i := range given {
		action, obj := given[i].Action, given[i].Object
		if reachHas(t, caller, action, obj) {
			t.Errorf("a caller has %s through a disabled principal of the namespace", action)
		}

		if !targetGives(t, target, action, obj) {
			t.Errorf("the target does not count %s of the disabled principal of the namespace", action)
		}
	}
}

// writeCallers reads callers as a write transaction does: SubjectsOf gives the
// principal with the subject disabled no subject, and GrantTargetSubjects gives
// its subjects.
type writeCallers struct {
	access.Callers

	disabled string
}

func (w writeCallers) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	if subject == w.disabled {
		return nil, nil
	}

	return w.Callers.SubjectsOf(ctx, subject)
}

func (w writeCallers) GrantTargetSubjects(ctx context.Context, subject string) ([]access.Subject, error) {
	return w.Callers.SubjectsOf(ctx, subject)
}

// checkListedDisabledBot checks the filter of the namespace list alone: the
// list gives rec as disabled, and the read of the record still gives it as
// enabled. The caller must get nothing through it.
func checkListedDisabledBot(t *testing.T, rs reachStore, rec principal.Principal) {
	t.Helper()

	cfg := reachConfig(rs)
	cfg.Principals = listedDisabledBot{PrincipalNamespaces: rs, list: disabledBot{PrincipalNamespaces: rs, rec: rec}}

	caller, err := access.ReachOf(t.Context(), cfg, "prn-a")
	if err != nil {
		t.Fatalf("reach over a list with a disabled principal: %v", err)
	}

	if reachHas(t, caller, identity.ActionNamespaceRead, identity.NamespaceObject("acme")) {
		t.Error("a caller acts as a principal that the list of the namespace gives as disabled")
	}
}

// listedDisabledBot reads the list of a namespace from list and each record
// from the embedded port.
type listedDisabledBot struct {
	access.PrincipalNamespaces

	list disabledBot
}

func (l listedDisabledBot) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, q principal.Query,
) ([]principal.Principal, int64, error) {
	return l.list.ListNamespacePrincipals(ctx, ns, q)
}

// disabledBot answers rec for its principal, also in the list of a namespace.
// No store method disables a principal of a namespace.
type disabledBot struct {
	access.PrincipalNamespaces

	rec principal.Principal
}

func (d disabledBot) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == d.rec.ID {
		return d.rec, nil
	}

	return d.PrincipalNamespaces.GetPrincipal(ctx, id)
}

func (d disabledBot) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, q principal.Query,
) ([]principal.Principal, int64, error) {
	rows, n, err := d.PrincipalNamespaces.ListNamespacePrincipals(ctx, ns, q)
	for i := range rows {
		if rows[i].ID == d.rec.ID {
			rows[i] = d.rec
		}
	}

	return rows, n, err
}
