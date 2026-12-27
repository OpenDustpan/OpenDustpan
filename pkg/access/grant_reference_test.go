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
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestGrantRoleReference(t *testing.T) {
	t.Parallel()

	server := identity.ServerObject()
	for _, tc := range []struct {
		role string
		want []access.HeldAction
	}{
		{access.RoleSiteAdministrator, []access.HeldAction{{Action: identity.ActionPrincipalManageTokens, Object: server}}},
		{access.RoleViewer, nil},
	} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.person(t, "bob")
			in := access.GrantInput{ExpiresAt: nil, Object: server, Role: tc.role, Subject: prn("bob")}
			checkRoleReference(t, hiddenReachService(t, f), in, tc.want)
		})
	}
}

func checkRoleReference(t *testing.T, svc *access.Service, in access.GrantInput, want []access.HeldAction) {
	t.Helper()

	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if err != nil || ref == nil {
		t.Fatalf("grant %s has no reference or failed: %v", in.Role, err)
	}

	if got, fromRole := ref.RoleReachForTest(); !fromRole || !slices.Equal(got, want) {
		t.Fatalf("reach = %v, from role = %t, want %v from role", got, fromRole, want)
	}
}

func grantAfterRoleChange(t *testing.T, obj identity.Object) (*fixture, *access.Service, access.GrantInput) {
	t.Helper()

	f := newFixture(t)
	f.person(t, "bob")
	role := f.customRole(t, identity.ActionUnitRead)
	svc, _, _ := racingService(t, f, once(func() {
		updated := role
		updated.Actions = []identity.Action{identity.ActionUnitRead, identity.ActionPrincipalManageTokens}
		e := storetest.ServerChange(time.Unix(1, 0), "role:"+role.ID)
		if err := f.store.UpdateRole(t.Context(), updated, e, nil); err != nil {
			t.Errorf("racing role update: %v", err)
		}
	}))

	return f, svc, access.GrantInput{ExpiresAt: nil, Object: obj, Role: role.ID, Subject: prn("bob")}
}

func TestGrantRoleReferenceRefusesNamespaceDelegation(t *testing.T) {
	t.Parallel()

	f, svc, in := grantAfterRoleChange(t, identity.NamespaceObject("acme"))
	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if !errors.Is(err, access.ErrInvalid) || ref != nil {
		t.Fatalf(
			"namespace delegation has reference = %t, error = %v, want no reference and ErrInvalid",
			ref != nil,
			err,
		)
	}

	grants, err := f.store.GrantsOf(t.Context(), in.Subject)
	if err != nil || len(grants) != 0 {
		t.Fatalf("grants = %d, error = %v, want no grants", len(grants), err)
	}
}

func TestGrantRoleReferenceNamespaceTokenManagement(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "bob")
	role := f.customRole(t, identity.ActionNamespaceManagePrincipalTokens)
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: role.ID, Subject: prn("bob"),
	}
	checkRoleReference(t, f.svc, in, nil)
}

func TestGrantRoleReferenceUsesTransactionRole(t *testing.T) {
	t.Parallel()

	obj := identity.ServerObject()
	_, svc, in := grantAfterRoleChange(t, obj)
	checkRoleReference(t, svc, in, []access.HeldAction{{Action: identity.ActionPrincipalManageTokens, Object: obj}})
}

func adminDelegation(t *testing.T, f *fixture) access.GrantInput {
	t.Helper()

	f.person(t, "bob")
	f.installationService(t, "prn-svc-unit", "renamed-service")

	return access.GrantInput{
		ExpiresAt: nil, Object: identity.PrincipalObject("prn-svc-unit"),
		Role: access.RoleTokenManager, Subject: prn("bob"),
	}
}

func TestGrantAdminDelegation(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"direct", "group"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			in := adminDelegation(t, f)
			if name == "group" {
				in.Subject = f.group(t, "holders")
			}

			p := placedUnit(t, f)
			role := f.customRole(t, identity.ActionUnitReadOutputs, identity.ActionUnitRead)
			f.grant(t, prn("svc-unit"), role.ID, p.unit)
			ops := f.group(t, "operators", "svc-unit")
			svc, _, _ := racingService(t, f, once(func() {
				f.grant(t, ops, role.ID, p.col)
			}))

			ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
			if err != nil || ref == nil {
				t.Fatalf("grant token-manager: %v", err)
			}

			f.grant(t, prn("svc-unit"), access.RoleInstallationOperator, identity.ServerObject())
			want := []access.HeldAction{
				{Action: identity.ActionUnitRead, Object: p.col},
				{Action: identity.ActionUnitRead, Object: p.unit},
				{Action: identity.ActionUnitReadOutputs, Object: p.col},
				{Action: identity.ActionUnitReadOutputs, Object: p.unit},
			}
			if got := ref.PrincipalReachForTest(); !slices.Equal(got, want) {
				t.Fatalf("principal reach = %v, want %v", got, want)
			}
		})
	}
}

func TestGrantAdminDelegationChangedRole(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := adminDelegation(t, f)
	role := f.customRole(t, identity.ActionPrincipalManageTokens)
	in.Role = role.ID
	svc, _, _ := racingService(t, f, once(func() {
		role.Actions = []identity.Action{identity.ActionUnitRead}
		e := storetest.ServerChange(time.Unix(1, 0), "role:"+role.ID)
		if err := f.store.UpdateRole(t.Context(), role, e, nil); err != nil {
			t.Errorf("racing role update: %v", err)
		}
	}))

	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if ref != nil || !errors.Is(err, access.ErrInvalid) {
		t.Fatalf("got reference = %t, error = %v, want no reference and ErrInvalid", ref != nil, err)
	}

	grants, err := f.store.GrantsOf(t.Context(), in.Subject)
	if err != nil || len(grants) != 0 {
		t.Fatalf("grants = %d, error = %v, want no grants", len(grants), err)
	}
}

func TestGrantAdminDelegationEmpty(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := adminDelegation(t, f)
	svc := poolService(t, f)
	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if err != nil || ref == nil {
		t.Fatalf("grant token-manager: %v", err)
	}

	if got := ref.PrincipalReachForTest(); got == nil || len(got) != 0 {
		t.Fatalf("principal reach = %#v, want an empty set", got)
	}

	f.checkGrantRefusal(t, admin(), svc, in, access.ErrAlreadyExists)
}

type targetReads struct {
	access.ReachReads

	change func(*principal.Principal) error
}

func (r targetReads) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p, err := r.ReachReads.GetPrincipal(ctx, id)
	if err == nil && id == "prn-svc-unit" {
		err = r.change(&p)
	}

	return p, err
}

func (r targetReads) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	if subject == prn("svc-unit") {
		return nil, context.DeadlineExceeded
	}

	return r.ReachReads.GrantsOf(ctx, subject)
}

type targetStore struct {
	txStore

	change func(*principal.Principal) error
}

func (s targetStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	return s.txStore.CreateGrant(ctx, g, fence, e, func(ctx context.Context, reads access.GrantReads) error {
		rr, ok := reads.(access.ReachReads)
		if !ok {
			return errNoReachReads
		}

		return check(ctx, targetReads{ReachReads: rr, change: s.change})
	})
}

func TestGrantAdminDelegationTarget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*principal.Principal) error
		want   error
	}{
		{"grants", func(*principal.Principal) error { return nil }, context.DeadlineExceeded},
		{"missing", func(*principal.Principal) error { return principal.ErrNotFound }, principal.ErrNotFound},
		{"failed", func(*principal.Principal) error { return context.Canceled }, context.Canceled},
		{"identity", func(p *principal.Principal) error { p.ID = "prn-other"; return nil }, access.ErrInvalid},
		{"kind", func(p *principal.Principal) error { p.Kind = principal.KindPerson; return nil }, access.ErrInvalid},
		{"namespace", func(p *principal.Principal) error { p.Namespace = "acme"; return nil }, access.ErrInvalid},
		{"malformed", func(p *principal.Principal) error { p.Subject = "canary\n"; return nil }, access.ErrInvalid},
		{"unknown", func(p *principal.Principal) error { p.Subject = "canary"; return nil }, access.ErrInvalid},
		{"other", func(p *principal.Principal) error { p.Subject = "bob"; return nil }, access.ErrInvalid},
		{"disabled unknown", func(p *principal.Principal) error {
			p.Subject, p.DisabledAt = "canary", time.Unix(5, 0)
			return nil
		}, access.ErrInvalid},
		{"disabled other", func(p *principal.Principal) error {
			p.Subject, p.DisabledAt = "bob", time.Unix(5, 0)

			return nil
		}, access.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			in := adminDelegation(t, f)
			var active atomic.Bool
			base := txStore{Store: f.store, inWrite: &active}
			st := targetStore{txStore: base, change: tc.change}
			message := f.checkGrantRefusal(t, admin(), poolServiceOver(t, f, st, &active), in, tc.want)
			early := tc.name == "identity" || tc.name == "malformed"
			if early && !strings.Contains(message, "installation service principal") {
				t.Fatalf("want rejection before the subject lookup, got %s", message)
			}

			if strings.HasSuffix(tc.name, "other") && !strings.Contains(message, "no matching principal subject") {
				t.Fatalf("want rejection by the subject check, got %s", message)
			}
		})
	}
}

// Only the transaction sees the damaged target. The caller covers the
// viewer grant, so preflight cannot mask an unchecked root in the proof.
func TestGrantCoveredDisabledTargetRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*principal.Principal) error
		want   error
	}{
		{"missing", func(*principal.Principal) error { return principal.ErrNotFound }, principal.ErrNotFound},
		{"unknown", func(p *principal.Principal) error { p.Subject = "canary"; return nil }, access.ErrInvalid},
		{"other", func(p *principal.Principal) error { p.Subject = "bob"; return nil }, access.ErrInvalid},
		{"grants", func(*principal.Principal) error { return nil }, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			in := adminDelegation(t, f)
			caller := f.accountAdministrator(t, "acct")
			f.grant(t, prn("svc-unit"), access.RoleViewer, identity.ServerObject())
			e := storetest.ServerChange(time.Unix(5, 0), principal.Ref("prn-svc-unit"))
			if err := f.store.DisablePrincipal(t.Context(), "prn-svc-unit", e); err != nil {
				t.Fatal(err)
			}
			var active atomic.Bool
			base := txStore{Store: f.store, inWrite: &active}
			st := targetStore{txStore: base, change: tc.change}
			message := f.checkGrantRefusal(t, caller, poolServiceOver(t, f, st, &active), in, tc.want)
			want := "create grant: " + access.ErrEscalation.Error() +
				`: the reach of principal "prn-svc-unit" is not inside the reach of the caller`
			if message != want {
				t.Fatalf("want escalation, got %s", message)
			}
		})
	}
}

func TestGrantAdminDelegationMissingReads(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := adminDelegation(t, f)
	f.checkGrantRefusal(t, admin(), hiddenReachService(t, f), in, access.ErrNoReachReadInWriteForTest)
}

func TestGrantAdminDelegationDenied(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := adminDelegation(t, f)
	caller := admin()
	caller.Subject = identity.NamespaceServiceSubject("acme")
	var active atomic.Bool
	base := txStore{Store: f.store, inWrite: &active}
	st := targetStore{
		txStore: base,
		change: func(*principal.Principal) error {
			t.Error("read the target in the transaction before authorization")
			return context.Canceled
		},
	}
	f.checkGrantRefusal(t, caller, poolServiceOver(t, f, st, &active), in, identity.ErrDenied)
}

func (f *fixture) checkGrantRefusal(
	t *testing.T, caller identity.Principal, svc *access.Service, in access.GrantInput, want error,
) string {
	t.Helper()

	ctx := t.Context()
	counts := func() (int, int) {
		t.Helper()

		grants, err := f.store.GrantsOf(ctx, in.Subject)
		if err != nil {
			t.Fatalf("list grants: %v", err)
		}

		page, err := f.store.List(ctx, audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatalf("list audit entries: %v", err)
		}

		return len(grants), len(page.Entries)
	}

	grants, entries := counts()
	ref, err := svc.GrantWithReferenceForTest(ctx, testEntry(), caller, in)
	if ref != nil || !errors.Is(err, want) || strings.Contains(err.Error(), "canary") {
		t.Fatalf("got reference = %t, error = %v, want no reference and %v", ref != nil, err, want)
	}

	if g, e := counts(); g != grants || e != entries {
		t.Fatalf("got %d grants and %d audit entries, want %d and %d", g, e, grants, entries)
	}

	return err.Error()
}

func TestGrantDuplicateDiscardsRoleReference(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "bob")
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.ServerObject(), Role: access.RoleSiteAdministrator, Subject: prn("bob"),
	}
	f.grant(t, in.Subject, in.Role, in.Object)

	ref, err := f.svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if !errors.Is(err, access.ErrAlreadyExists) || ref != nil {
		t.Fatalf(
			"duplicate grant has reference = %t, error = %v, want no reference and ErrAlreadyExists",
			ref != nil,
			err,
		)
	}
}

// TestGrantAdminDelegationDisabledTarget checks that an administrator and a
// granter with a covering reach get the same reference on a disabled target.
func TestGrantAdminDelegationDisabledTarget(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := adminDelegation(t, f)
	f.grant(t, prn("svc-unit"), access.RoleViewer, identity.ServerObject())
	caller := f.accountAdministrator(t, "acct")

	e := storetest.ServerChange(time.Unix(5, 0), principal.Ref("prn-svc-unit"))
	if err := f.store.DisablePrincipal(t.Context(), "prn-svc-unit", e); err != nil {
		t.Fatalf("disable the target: %v", err)
	}

	svc := poolService(t, f)

	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if err != nil || ref == nil {
		t.Fatalf("administrator grant on a disabled target: %v", err)
	}

	approved := ref.PrincipalReachForTest()
	if len(approved) == 0 {
		t.Error("administrator approved no actions for a viewer")
	}

	f.person(t, "carol")
	in.Subject = prn("carol")

	covered, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), caller, in)
	if err != nil || covered == nil {
		t.Fatalf("covered grant on a disabled target: %v", err)
	}

	if got, ok := covered.ProofReachForTest(); !ok || len(got) == 0 || !slices.Equal(got, approved) {
		t.Errorf("proof reach = %v, from proof = %t, want the same nonempty reach as the administrator", got, ok)
	}

	f.checkEnabledReach(t, in.Object.PrincipalID(), approved)
}

func (f *fixture) checkEnabledReach(t *testing.T, id string, approved []access.HeldAction) {
	t.Helper()
	p, err := f.store.GetPrincipal(t.Context(), id)
	if err != nil || p.DisabledAt.IsZero() {
		t.Fatalf("target did not stay disabled: %v", err)
	}
	entry := storetest.ServerChange(time.Unix(6, 0), principal.Ref(id))
	if enableErr := f.store.EnablePrincipal(t.Context(), id, entry); enableErr != nil {
		t.Fatal(enableErr)
	}
	enabled, err := f.svc.ReachForTest(t.Context(), p.ID)
	if err != nil || !slices.Equal(enabled, approved) {
		t.Fatalf("enabled reach = %v, %v, want %v", enabled, err, approved)
	}
}

var errDeepSubjects = errors.New("deep subject read")

type deepReads struct {
	access.ReachReads
}

func (r deepReads) GrantTargetSubjects(ctx context.Context, subject string) ([]access.Subject, error) {
	if subject == "deep-service" {
		return nil, errDeepSubjects
	}

	return r.ReachReads.GrantTargetSubjects(ctx, subject)
}

type deepStore struct {
	txStore
}

func (s deepStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	return s.txStore.CreateGrant(ctx, g, fence, e, func(ctx context.Context, reads access.GrantReads) error {
		rr, ok := reads.(access.ReachReads)
		if !ok {
			return errNoReachReads
		}

		return check(ctx, deepReads{ReachReads: rr})
	})
}

func deepDelegation(t *testing.T, f *fixture) access.GrantInput {
	t.Helper()

	in := adminDelegation(t, f)
	f.installationService(t, "prn-svc-deep", "deep-service")
	f.grant(t, prn("svc-unit"), access.RoleTokenManager, identity.PrincipalObject("prn-svc-deep"))
	f.grant(t, prn("svc-deep"), access.RoleViewer, identity.ServerObject())

	return in
}

// TestGrantAdminDelegationTransitive checks that the reference holds the
// actions of a principal that the target can act as.
func TestGrantAdminDelegationTransitive(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := deepDelegation(t, f)

	ref, err := poolService(t, f).GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if err != nil || ref == nil {
		t.Fatalf("grant token-manager: %v", err)
	}

	got := ref.PrincipalReachForTest()
	for _, want := range []access.HeldAction{
		{Action: identity.ActionPrincipalManageTokens, Object: identity.PrincipalObject("prn-svc-deep")},
		{Action: identity.ActionUnitRead, Object: identity.ServerObject()},
	} {
		if !slices.Contains(got, want) {
			t.Errorf("principal reach = %v, want it to hold %v", got, want)
		}
	}
}

// TestGrantAdminDelegationDeepReadFailure checks that a failed subject read
// below the target refuses the grant and does not give a smaller reach.
func TestGrantAdminDelegationDeepReadFailure(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := deepDelegation(t, f)

	var active atomic.Bool

	st := deepStore{txStore{Store: f.store, inWrite: &active}}
	f.checkGrantRefusal(t, admin(), poolServiceOver(t, f, st, &active), in, errDeepSubjects)
}

// TestGrantAdminDelegationTargetID checks that a stored principal with an ID
// that is not valid gives no reference.
func TestGrantAdminDelegationTargetID(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	in := adminDelegation(t, f)
	f.installationService(t, "prn svc", "bad-id")
	in.Object = identity.PrincipalObject("prn svc")
	f.checkGrantRefusal(t, admin(), poolService(t, f), in, access.ErrInvalid)
}
