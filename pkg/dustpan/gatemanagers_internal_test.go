package dustpan

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

var errManagersDown = errors.New("store down")

// managerFixture is an installation with a store, its services and the gate
// configuration service of the server.
type managerFixture struct {
	cfg        *settings
	store      *sqlite.Store
	grants     *access.Service
	principals *principal.Service
	managers   gateManagers
	gates      *gate.ConfigService
}

func newManagerFixture(t *testing.T) managerFixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.settingsConfig = settingsConfig{
		store: st.SettingStore(), declarations: access.SettingDeclarations(), static: nil,
	}

	grants, err := newAccessService(cfg)
	if err != nil || grants == nil {
		t.Fatalf("newAccessService = %v, %v, want a service", grants, err)
	}

	principals, err := newPrincipalService(cfg, grants)
	if err != nil || principals == nil {
		t.Fatalf("newPrincipalService = %v, %v, want a service", principals, err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	gates, err := newGateConfigService(cfg, namespaces, principals, grants)
	if err != nil || gates == nil {
		t.Fatalf("newGateConfigService = %v, %v, want a service", gates, err)
	}

	return managerFixture{
		cfg:        cfg,
		store:      st,
		grants:     grants,
		principals: principals,
		managers:   newGateManagers(cfg, grants),
		gates:      gates,
	}
}

// siteAdministrator makes the person subject and gives it the role
// site-administrator.
func (f managerFixture) siteAdministrator(t *testing.T, subject string) principal.Principal {
	t.Helper()

	p := createPerson(t, f.principals, subject)
	f.grantSite(t, p.ID)

	return p
}

func (f managerFixture) grantSite(t *testing.T, id string) {
	t.Helper()

	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.ServerObject(), Role: access.RoleSiteAdministrator,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}
	if _, err := f.grants.Grant(t.Context(), adminEntry(), admin(), in); err != nil {
		t.Fatalf("grant the role to %s: %v", id, err)
	}
}

// managersOf returns the subjects that EachManager gives for caller.
func managersOf(t *testing.T, m gateManagers, caller identity.Principal) []gate.Subject {
	t.Helper()

	var got []gate.Subject

	err := m.EachManager(
		t.Context(), caller, identity.ActionInstallationManageGates, identity.ServerObject(),
		func(s gate.Subject) (bool, error) {
			got = append(got, s)

			return true, nil
		},
	)
	if err != nil {
		t.Fatalf("EachManager() = %v", err)
	}

	return got
}

// TestGateManagersLeaveOutWhoCannotSignInAgain proves that a break-glass
// account and a temporary administrator are no managers, that a person counts
// with a session and its groups, and that the caller counts only when no person
// is left.
func TestGateManagersLeaveOutWhoCannotSignInAgain(t *testing.T) {
	t.Parallel()

	f := newManagerFixture(t)
	at := time.UnixMilli(1_760_000_000_000)

	glass := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-glass", Subject: "break-glass:one",
		DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}

	change := storetest.ServerChange(at, principal.Ref(glass.ID))
	if err := f.store.CreatePrincipal(t.Context(), glass, change); err != nil {
		t.Fatalf("create the break-glass account: %v", err)
	}

	f.grantSite(t, glass.ID)

	temp := f.siteAdministrator(t, "temp")
	record := tempadmin.TempAdmin{
		CreatedAt: at, ExpiresAt: at.Add(time.Hour), EndedAt: time.Time{}, ReviewOpenedAt: time.Time{},
		PrincipalID: temp.ID, Subject: temp.Subject, CreatedBy: "tester", Reason: "test",
	}

	change = storetest.ServerChange(at, tempadmin.Ref(temp.ID))
	if err := f.store.CreateTempAdmin(t.Context(), record, change); err != nil {
		t.Fatalf("record the temporary administrator: %v", err)
	}

	got := managersOf(t, f.managers, admin())
	if len(got) != 1 || got[0].ID != "admin" || got[0].Credential != gate.CredentialAccessToken {
		t.Fatalf("managers with no person = %+v, want the caller with its access token", got)
	}

	caller := admin()
	caller.Subject, caller.Admin = glass.Subject, false
	caller.Kind, caller.Credential = identity.KindPerson, identity.CredentialSession

	if got = managersOf(t, f.managers, caller); len(got) != 0 {
		t.Fatalf("managers for a break-glass caller = %+v, want none", got)
	}

	caller.Subject = temp.Subject
	wantNoLastingManager(t, f.managers, caller)

	ada := f.siteAdministrator(t, "ada")
	group := createGroup(t, f.principals, "platform")

	if _, err := f.principals.AddMember(t.Context(), adminEntry(), admin(), group.ID, ada.ID); err != nil {
		t.Fatalf("add the member: %v", err)
	}

	got = managersOf(t, f.managers, admin())
	if len(got) != 1 || got[0].PrincipalID != ada.ID || got[0].Credential != gate.CredentialSession ||
		!slices.Equal(got[0].GroupIDs, []string{group.ID}) {
		t.Fatalf("managers = %+v, want only ada with a session and its group", got)
	}
}

// wantNoLastingManager fails the test when m gives a manager for caller, or not
// the error that names the temporary administrator.
func wantNoLastingManager(t *testing.T, m gateManagers, caller identity.Principal) {
	t.Helper()

	err := m.EachManager(
		t.Context(), caller, identity.ActionInstallationManageGates, identity.ServerObject(),
		func(s gate.Subject) (bool, error) {
			t.Errorf("a temporary administrator counts as the manager %+v", s)

			return true, nil
		},
	)
	if !errors.Is(err, gate.ErrNoLastingManager) {
		t.Fatalf("EachManager for a temporary administrator = %v, want ErrNoLastingManager", err)
	}
}

// failingPersons and failingTemps answer each read with an error.
type (
	failingPersons struct{}
	failingTemps   struct{}
)

func (failingPersons) EachPersonWith(
	context.Context, identity.Action, identity.Object, func(principal.Principal) (bool, error),
) error {
	return errManagersDown
}

func (failingTemps) GetTempAdmin(context.Context, string) (tempadmin.TempAdmin, error) {
	return tempadmin.TempAdmin{}, errManagersDown
}

// TestGateManagersFailClosed proves that a read that fails is an error, and not
// the answer that there is no manager.
func TestGateManagersFailClosed(t *testing.T) {
	t.Parallel()

	f := newManagerFixture(t)
	f.siteAdministrator(t, "ada")

	noPersons, noTemps := f.managers, f.managers
	noPersons.persons, noTemps.temporary = failingPersons{}, failingTemps{}

	for name, m := range map[string]gateManagers{"persons": noPersons, "temporary administrators": noTemps} {
		err := m.EachManager(
			t.Context(), admin(), identity.ActionInstallationManageGates, identity.ServerObject(),
			func(gate.Subject) (bool, error) { return true, nil },
		)
		if !errors.Is(err, errManagersDown) {
			t.Errorf("EachManager with failing %s = %v, want the error", name, err)
		}
	}
}

// TestBootstrapTokenHasNoRecentSignIn proves that a new installation, which has
// only its bootstrap administrator, refuses a limit on the age of the sign-in:
// the token of the bootstrap administrator never meets it.
func TestBootstrapTokenHasNoRecentSignIn(t *testing.T) {
	t.Parallel()

	f := newManagerFixture(t)

	put := func() error {
		entry := adminEntry()
		entry.Action, entry.Object = string(identity.ActionInstallationManageGates), "installation"

		_, err := f.gates.PutAccessLimit(t.Context(), gate.AccessLimit{
			Scope: gate.InstallationScope(), ID: "recent", Version: 0,
			Policy: `forbid (principal, action, resource) unless { context.authAgeSeconds < 900 };`,
		}, 0, admin(), entry)
		if err != nil {
			return err
		}

		return nil
	}

	if err := put(); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("save with only the bootstrap administrator = %v, want ErrInvalid", err)
	}

	f.siteAdministrator(t, "ada")

	if err := put(); err != nil {
		t.Fatalf("save with a person who can sign in = %v, want nil", err)
	}
}

// TestAccessLimitSaveAsksTheStoredGrants proves that the save of the server
// follows the stored grants and groups: a limit that excepts a group is refused
// while no administrator is in the group, and stored when one is.
func TestAccessLimitSaveAsksTheStoredGrants(t *testing.T) {
	t.Parallel()

	f := newManagerFixture(t)
	ada := f.siteAdministrator(t, "ada")
	group := createGroup(t, f.principals, "platform")

	put := func() error {
		entry := adminEntry()
		entry.Action, entry.Object = string(identity.ActionInstallationManageGates), "installation"

		_, err := f.gates.PutAccessLimit(t.Context(), gate.AccessLimit{
			Scope:   gate.InstallationScope(),
			ID:      "only-platform",
			Version: 0,
			Policy:  `forbid (principal, action, resource) unless { principal in OpenDustpan::Group::"` + group.ID + `" };`,
		}, 0, admin(), entry)
		if err != nil {
			return err
		}

		return nil
	}

	if err := put(); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("save with no administrator in the group = %v, want ErrInvalid", err)
	}

	if _, err := f.principals.AddMember(t.Context(), adminEntry(), admin(), group.ID, ada.ID); err != nil {
		t.Fatalf("add the member: %v", err)
	}

	if err := put(); err != nil {
		t.Fatalf("save with an administrator in the group = %v, want nil", err)
	}
}
