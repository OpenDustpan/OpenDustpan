package gate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
)

// lockoutEngine returns the real engine with the actions of these tests.
func lockoutEngine() *cedargo.Engine {
	return cedargo.New(cedargo.WithAccessActions(
		"unit:write", "namespace:manage-gates", "installation:manage-gates", "installation:read-gates",
	))
}

// lockoutCase is one limit and the scopes where the save must refuse it.
type lockoutCase struct {
	name   string
	policy string
	// refused holds the scopes that refuse the text. Each other scope stores it.
	refused []string
}

const (
	manageNamespace    = `OpenDustpan::Action::"namespace:manage-gates"`
	manageInstallation = `OpenDustpan::Action::"installation:manage-gates"`
	platformGroup      = `OpenDustpan::Group::"grp-platform"`
)

func lockoutCases() []lockoutCase {
	both := []string{"installation", "acme"}

	return []lockoutCase{
		{
			"housekeeping principal without the server",
			`forbid (principal == OpenDustpan::Principal::"prn-housekeeping-token-sweep", action, resource);`,
			append([]string{"acme/shop"}, both...),
		},
		{
			"housekeeping principal and the server",
			`forbid (principal == OpenDustpan::Principal::"prn-housekeeping-token-sweep", action, resource) ` +
				`when { context.principal.credential == "server" };`, nil,
		},
		{"everything", `forbid (principal, action, resource);`, both},
		{"always true clause", `forbid (principal, action, resource) when { true };`, both},
		{
			"every session", `forbid (principal, action, resource) when { context.principal.credential == "session" };`,
			both,
		},
		{
			"every person", `forbid (principal, action, resource) when { context.principal.kind == "person" };`, both,
		},
		{
			"group test that is always true",
			`forbid (principal, action, resource) when { principal in ` + platformGroup + ` || true };`, both,
		},
		{
			"unless that is never true",
			`forbid (principal, action, resource) unless { principal in ` + platformGroup + ` && false };`, both,
		},
		{
			"policy that gives an error",
			`forbid (principal, action, resource) when { context.authAgeSeconds + 9223372036854775807 + 1 > 0 };`, both,
		},
		{"manage the namespace", `forbid (principal, action == ` + manageNamespace + `, resource);`, both},
		{
			"manage in a set",
			`forbid (principal, action in [` + manageNamespace + `, ` + manageNamespace + `], resource);`,
			both,
		},
		{
			"manage the installation", `forbid (principal, action == ` + manageInstallation + `, resource);`,
			[]string{"installation", "acme", "acme/shop"},
		},
		{
			"manage the installation in a clause",
			`forbid (principal, action, resource) when { action == ` + manageInstallation + ` && principal in ` +
				platformGroup + ` };`,
			[]string{"acme", "acme/shop"},
		},
		{"one other action", `forbid (principal, action == OpenDustpan::Action::"unit:write", resource);`, nil},
		{"except a group", `forbid (principal, action, resource) unless { principal in ` + platformGroup + ` };`, nil},
		{"only a group", `forbid (principal, action, resource) when { principal in ` + platformGroup + ` };`, nil},
		{
			"except one person",
			`forbid (principal, action, resource) unless { principal == OpenDustpan::Principal::"prn-ada" };`, nil,
		},
		{
			"except the members of two groups",
			`forbid (principal, action, resource) unless { principal in ` + platformGroup +
				` && principal in OpenDustpan::Group::"grp-sre" };`, nil,
		},
		{
			"except a member of one group and not of another",
			`forbid (principal, action, resource) unless { principal in ` + platformGroup +
				` && !(principal in OpenDustpan::Group::"grp-sre") };`, nil,
		},
		{"services", `forbid (principal, action, resource) when { context.principal.kind == "service" };`, nil},
		{"old sign-in", `forbid (principal, action, resource) unless { context.authAgeSeconds < 900 };`, nil},
		{
			"every sign-in that is not of this second",
			`forbid (principal, action, resource) when { context.authAgeSeconds > 0 };`, both,
		},
		{
			"a sign-in after one minute",
			`forbid (principal, action, resource) unless { context.authAgeSeconds < 60 };`, both,
		},
		{
			"each age but the first and the last one",
			`forbid (principal, action, resource) unless { context.authAgeSeconds == 0 || context.authAgeSeconds == 300 };`,
			both,
		},
		{
			"each age but the first and the last one, as a range",
			`forbid (principal, action, resource) when { context.authAgeSeconds > 0 && context.authAgeSeconds < 300 };`,
			both,
		},
		{
			"the last ages, with a product",
			`forbid (principal, action, resource) when { context.authAgeSeconds * 1000 > 290000 };`, both,
		},
		{
			"the first ages, with a product",
			`forbid (principal, action, resource) when { context.authAgeSeconds * 1000 < 5000 };`, both,
		},
		{
			"the middle of the first 5 minutes",
			`forbid (principal, action, resource) when { context.authAgeSeconds == 150 };`, both,
		},
		{
			"a new sign-in", `forbid (principal, action, resource) when { context.authAgeSeconds < 60 };`, both,
		},
		{
			"a new sign-in of one group and an old one of the others",
			`forbid (principal, action, resource) when { context.authAgeSeconds < 60 && principal in ` + platformGroup +
				` || context.authAgeSeconds >= 60 && !(principal in ` + platformGroup + `) };`, both,
		},
		{
			"access tokens",
			`forbid (principal, action, resource) when { context.principal.credential == "access-token" };`, nil,
		},
	}
}

// TestPutAccessLimitRefusesALockout proves that the save refuses a limit that
// leaves no person who can remove it, and stores nothing.
func TestPutAccessLimitRefusesALockout(t *testing.T) {
	t.Parallel()

	scopes := map[string]gate.Scope{
		"installation": gate.InstallationScope(), "acme": gate.NamespaceScope("acme"),
		"acme/shop": gate.CollectionScope("acme", "shop"),
	}

	for _, tt := range lockoutCases() {
		for name, scope := range scopes {
			t.Run(tt.name+" in "+name, func(t *testing.T) {
				t.Parallel()

				var want error
				if slices.Contains(tt.refused, name) {
					want = gate.ErrInvalid
				}

				checkLockoutSave(t, scope, tt.policy, want)
			})
		}
	}
}

// checkLockoutSave saves policy at scope with no manager, so only the check of
// the limit alone decides.
func checkLockoutSave(t *testing.T, scope gate.Scope, policy string, want error) {
	t.Helper()

	svc, st := newManagedService(t, &fakeManagers{
		subjects: nil, err: nil, visited: 0, action: "", object: identity.Object{},
	})

	limit := goodLimit(scope)
	limit.Policy = policy

	_, err := svc.PutAccessLimit(t.Context(), limit, 0, callerPrincipal(), callerEntry())
	if !errors.Is(err, want) || (err == nil) != (len(st.writes) == 1) {
		t.Fatalf("PutAccessLimit() = %v with %d writes, want %v", err, len(st.writes), want)
	}
}

// brokenEngine answers the lockout check with a failure.
type brokenEngine struct {
	*cedargo.Engine

	principalsErr error
	groupsErr     error
	actionsErr    error
	evalErr       error
	// short makes Evaluate give no answer and no error.
	short bool
}

func (e brokenEngine) LimitPrincipals(ctx context.Context, text string) ([]string, error) {
	return namesOr(ctx, text, e.principalsErr, e.Engine.LimitPrincipals)
}

func (e brokenEngine) LimitGroups(ctx context.Context, text string) ([]string, error) {
	return namesOr(ctx, text, e.groupsErr, e.Engine.LimitGroups)
}

func (e brokenEngine) LimitActions(ctx context.Context, text string) ([]string, error) {
	return namesOr(ctx, text, e.actionsErr, e.Engine.LimitActions)
}

// namesOr returns failure, or the names that read gives for text.
func namesOr(
	ctx context.Context, text string, failure error, read func(context.Context, string) ([]string, error),
) ([]string, error) {
	if failure != nil {
		return nil, failure
	}

	return read(ctx, text)
}

func (e brokenEngine) Evaluate(ctx context.Context, set gate.PolicySet, rs []gate.Request) ([]gate.Answer, error) {
	if e.evalErr != nil || e.short {
		return nil, e.evalErr
	}

	answers, err := e.Engine.Evaluate(ctx, set, rs)
	if err != nil {
		return nil, fmt.Errorf("evaluate: %w", err)
	}

	return answers, nil
}

// TestPutAccessLimitFailsClosedOnTheLockoutCheck proves that a save with no
// answer of the lockout check stores nothing.
func TestPutAccessLimitFailsClosedOnTheLockoutCheck(t *testing.T) {
	t.Parallel()

	for name, engine := range map[string]brokenEngine{
		"no principals":   {lockoutEngine(), errEngineDown, nil, nil, nil, false},
		"no groups":       {lockoutEngine(), nil, errEngineDown, nil, nil, false},
		"no actions":      {lockoutEngine(), nil, nil, errEngineDown, nil, false},
		"no evaluation":   {lockoutEngine(), nil, nil, nil, errEngineDown, false},
		"missing answers": {lockoutEngine(), nil, nil, nil, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc, st := newObjectService(t, engine)

			_, err := svc.PutAccessLimit(
				t.Context(), goodLimit(gate.NamespaceScope("acme")), 0, callerPrincipal(), callerEntry(),
			)
			if err == nil || errors.Is(err, gate.ErrInvalid) || len(st.writes) != 0 {
				t.Fatalf("PutAccessLimit() = %v with %d writes, want a failure and no write", err, len(st.writes))
			}
		})
	}
}

// callerManages gives the caller as the only manager, with a session.
type callerManages struct{}

func (callerManages) EachManager(
	_ context.Context, caller identity.Principal, _ identity.Action, _ identity.Object,
	visit func(gate.Subject) (bool, error),
) error {
	_, err := visit(manager("prn-" + caller.Subject))

	return err
}

// manager returns a person of the record id in groups, with a session.
func manager(id string, groups ...string) gate.Subject {
	return gate.Subject{
		ID: id, PrincipalID: id, GroupIDs: groups, Kind: gate.PrincipalPerson, Credential: gate.CredentialSession,
		AuthAt: time.Time{}, BreakGlassAccount: false, Housekeeping: false, Job: nil,
	}
}

// tokenOf returns person with an access token.
func tokenOf(person gate.Subject) gate.Subject {
	person.Credential = gate.CredentialAccessToken

	return person
}

// fakeManagers gives subjects in order, and then err. It records what it was
// asked for.
type fakeManagers struct {
	subjects []gate.Subject
	err      error
	visited  int
	action   identity.Action
	object   identity.Object
}

func (m *fakeManagers) EachManager(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
	visit func(gate.Subject) (bool, error),
) error {
	m.action, m.object = action, obj

	for i := range m.subjects {
		m.visited++

		if more, err := visit(m.subjects[i]); err != nil || !more {
			return err
		}
	}

	return m.err
}

// wantCall fails the test when m was not asked for the action that deletes a
// limit of scope.
func (m *fakeManagers) wantCall(t *testing.T, scope gate.Scope) {
	t.Helper()

	action, obj := identity.ActionNamespaceManageGates, identity.NamespaceObject("acme")
	if scope == gate.InstallationScope() {
		action, obj = identity.ActionInstallationManageGates, identity.ServerObject()
	}

	if m.action != action || m.object != obj {
		t.Fatalf("asked for %s on %s, want %s on %s", m.action, m.object, action, obj)
	}
}

const (
	exceptPlatform = `forbid (principal, action, resource) unless { principal in ` + platformGroup + ` };`
	onlyPlatform   = `forbid (principal, action, resource) when { principal in ` + platformGroup + ` };`
)

// TestPutAccessLimitKeepsAManager proves that a save asks about the persons
// who hold the action now, next to the stored limits, and that it refuses the
// limit when none of them is left.
func TestPutAccessLimitKeepsAManager(t *testing.T) {
	t.Parallel()

	inst, acme := gate.InstallationScope(), gate.NamespaceScope("acme")
	stored := func(scope gate.Scope, id gate.ID, policy string) gate.AccessLimit {
		return gate.AccessLimit{Scope: scope, ID: id, Version: 1, Policy: policy}
	}
	out, in := manager("prn-out"), manager("prn-in", "grp-platform")

	for name, tc := range map[string]struct {
		scope    gate.Scope
		policy   string
		managers []gate.Subject
		stored   []gate.AccessLimit
		refused  bool
		visited  int
		checked  int
	}{
		"no manager meets the exception": {inst, exceptPlatform, []gate.Subject{out}, nil, true, 1, 0},
		"one manager meets it":           {inst, exceptPlatform, []gate.Subject{out, in, out}, nil, false, 2, 0},
		"every manager is limited":       {acme, onlyPlatform, []gate.Subject{in, in}, nil, true, 2, 0},
		"there is no manager":            {acme, onlyPlatform, nil, nil, false, 0, 0},
		"with another limit of the scope": {
			acme, exceptPlatform,
			[]gate.Subject{out, in},
			[]gate.AccessLimit{stored(acme, "other", onlyPlatform)},
			true, 2, 0,
		},
		"with a limit of the installation": {
			acme, exceptPlatform,
			[]gate.Subject{out, in},
			[]gate.AccessLimit{stored(inst, "other", onlyPlatform)},
			true, 2, 0,
		},
		"a limit of the namespace does not hold for the installation": {
			inst, exceptPlatform,
			[]gate.Subject{in},
			[]gate.AccessLimit{stored(acme, "other", onlyPlatform)},
			false, 1, 0,
		},
		"next to limits that let the manager pass": {
			acme, exceptPlatform,
			[]gate.Subject{in},
			[]gate.AccessLimit{stored(acme, "other", exceptPlatform), stored(inst, "wide", exceptPlatform)},
			false, 1, 2,
		},
		"an access token has no recent sign-in": {
			inst, `forbid (principal, action, resource) unless { context.authAgeSeconds < 900 };`,
			[]gate.Subject{tokenOf(in)},
			nil, true, 1, 0,
		},
		"a session has a recent sign-in": {
			inst, `forbid (principal, action, resource) unless { context.authAgeSeconds < 900 };`,
			[]gate.Subject{tokenOf(in), in},
			nil, false, 2, 0,
		},
		"in the place of the stored limit": {
			acme, exceptPlatform,
			[]gate.Subject{in},
			[]gate.AccessLimit{stored(acme, "no-writes", onlyPlatform)},
			false, 1, 0,
		},
		"a stored limit in error": {
			acme, exceptPlatform,
			[]gate.Subject{in},
			[]gate.AccessLimit{stored(acme, "other", `forbid (principal, action`)},
			true, 1, 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			managers := &fakeManagers{
				subjects: tc.managers,
				err:      nil,
				visited:  0,
				action:   "",
				object:   identity.Object{},
			}
			svc, st := newManagedService(t, managers)
			st.limits = tc.stored

			limit := goodLimit(tc.scope)
			limit.Policy = tc.policy

			_, err := svc.PutAccessLimit(t.Context(), limit, 0, callerPrincipal(), callerEntry())
			if tc.refused != errors.Is(err, gate.ErrInvalid) || (err == nil) != (len(st.writes) == 1) {
				t.Fatalf("PutAccessLimit() = %v with %d writes, want refused %t", err, len(st.writes), tc.refused)
			}

			if len(st.checked) != tc.checked || managers.visited != tc.visited {
				t.Fatalf("the write names %v and the save asked %d managers, want %d limits and %d managers",
					st.checked, managers.visited, tc.checked, tc.visited)
			}

			managers.wantCall(t, tc.scope)
		})
	}
}

// TestPutAccessLimitStopsTheWalk proves that a save asks about no more than 500
// managers and is then refused.
func TestPutAccessLimitStopsTheWalk(t *testing.T) {
	t.Parallel()

	const most = 500

	managers := &fakeManagers{
		subjects: slices.Repeat([]gate.Subject{manager("prn-out")}, most+1),
		err:      nil, visited: 0, action: "", object: identity.Object{},
	}
	svc, st := newManagedService(t, managers)

	limit := goodLimit(gate.InstallationScope())
	limit.Policy = exceptPlatform

	_, err := svc.PutAccessLimit(t.Context(), limit, 0, callerPrincipal(), callerEntry())
	if !errors.Is(err, gate.ErrInvalid) || len(st.writes) != 0 || managers.visited != most {
		t.Fatalf("PutAccessLimit() = %v with %d writes and %d managers, want ErrInvalid, none and %d",
			err, len(st.writes), managers.visited, most)
	}
}

// TestPutAccessLimitNeedsALastingManager proves that a save is refused, with a
// text that says why, while only a temporary administrator manages the gates.
func TestPutAccessLimitNeedsALastingManager(t *testing.T) {
	t.Parallel()

	svc, st := newManagedService(t, &fakeManagers{
		subjects: nil, err: gate.ErrNoLastingManager, visited: 0, action: "", object: identity.Object{},
	})

	_, err := svc.PutAccessLimit(
		t.Context(), goodLimit(gate.NamespaceScope("acme")), 0, callerPrincipal(), callerEntry(),
	)
	if !errors.Is(err, gate.ErrInvalid) || !errors.Is(err, gate.ErrNoLastingManager) || len(st.writes) != 0 {
		t.Fatalf("PutAccessLimit() = %v with %d writes, want ErrInvalid and no write", err, len(st.writes))
	}
}

// managersPort is the port of the service that gives the managers.
type managersPort interface {
	EachManager(
		ctx context.Context, caller identity.Principal, action identity.Action, obj identity.Object,
		visit func(gate.Subject) (bool, error),
	) error
}

// newManagedService returns a service with the real engine and managers.
func newManagedService(t *testing.T, managers managersPort) (*gate.ConfigService, *objectStore) {
	t.Helper()

	st := &objectStore{
		Store: nil, writes: nil, stored: nil, gates: recordedGates{Objects: nil, store: nil},
		limits: nil, limitsErr: nil, checked: nil,
	}

	svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store: st, Namespaces: fakeNamespaces{}, Approvers: fakeGroups{}, Users: nil, Engine: lockoutEngine(),
		LimitGroups: allowReach, Managers: managers, Fresh: nil, Now: configNow,
	})
	if err != nil {
		t.Fatalf("NewConfigService() = %v", err)
	}

	return svc, st
}

// TestPutAccessLimitFailsClosedWithNoManagers proves that a save stores nothing
// when the server cannot read the managers or the stored limits.
func TestPutAccessLimitFailsClosedWithNoManagers(t *testing.T) {
	t.Parallel()

	broken := &fakeManagers{subjects: nil, err: errEngineDown, visited: 0, action: "", object: identity.Object{}}

	for name, tc := range map[string]struct {
		managers  managersPort
		limitsErr error
	}{
		"no port":          {nil, nil},
		"managers fail":    {broken, nil},
		"stored list fail": {callerManages{}, errEngineDown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc, st := newManagedService(t, tc.managers)
			st.limitsErr = tc.limitsErr

			_, err := svc.PutAccessLimit(
				t.Context(), goodLimit(gate.NamespaceScope("acme")), 0, callerPrincipal(), callerEntry(),
			)
			if err == nil || errors.Is(err, gate.ErrInvalid) || len(st.writes) != 0 {
				t.Fatalf("PutAccessLimit() = %v with %d writes, want a failure and no write", err, len(st.writes))
			}
		})
	}
}
