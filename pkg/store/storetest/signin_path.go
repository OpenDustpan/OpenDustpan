package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// signInPathCases are the cases of the rule of a sign-in path: each write
// that can leave the password sign-in at "false" with no identity provider
// applies the rule in its own transaction.
func signInPathCases() []restoreCase {
	return []restoreCase{
		{name: "a settings change applies the sign-in path rule in its transaction", test: testSignInPathSettings},
		{
			name: "a disable, an update and a delete of the last provider apply the sign-in path rule",
			test: testSignInPathProviders,
		},
		{
			name: "a concurrent settings change and provider disable leave a sign-in path",
			test: testSignInPathConcurrent,
		},
		{name: "a swap refuses a backup with no sign-in path as corrupt", test: testSignInPathRestore},
		{
			name: "a restore of a backup with no sign-in path fails with the rule and a denied entry",
			test: testSignInPathRestoreWorker,
		},
	}
}

// signInPathPorts holds the ports of a store that the rule reads.
type signInPathPorts struct {
	settings  setting.Store
	providers session.ProviderConfigStore
}

// signInPathPortsOf returns the ports of s, or skips the test when the store
// keeps no settings or no sign-in providers.
func signInPathPortsOf(t *testing.T, s BackupStore) signInPathPorts {
	t.Helper()

	seeder, ok := s.(SettingSeeder)
	if !ok {
		t.Skip("the store keeps no installation settings")
	}

	providers, ok := s.(session.ProviderConfigStore)
	if !ok {
		t.Skip("the store keeps no sign-in providers")
	}

	return signInPathPorts{settings: seeder.SettingPorts().Store, providers: providers}
}

// signInPathProvider is the ID of the provider of the cases.
const signInPathProvider = "corp-idp"

// createSignInProvider stores the provider id, enabled or not.
func createSignInProvider(t *testing.T, ports signInPathPorts, id string, enabled bool) {
	t.Helper()

	p := session.ProviderConfig{
		CreatedAt:    now(),
		UpdatedAt:    now(),
		ID:           id,
		Mode:         session.ModeOIDC,
		Issuer:       "https://" + id + ".example",
		DisplayName:  "Corp",
		ClientID:     "dustpan",
		SealedSecret: []byte("sealed secret"),
		Scopes:       nil,
		Directory:    nil, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		},
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil, Unreadable: nil,
		Version:    1,
		AutoCreate: false,
		Enabled:    enabled,
	}

	if err := ports.providers.CreateProviderConfig(t.Context(), p, signInEntry(id), allowReach); err != nil {
		t.Fatalf("create sign-in provider %s: %v", id, err)
	}
}

// disableOf returns the change of a disable of the provider id at its stored
// version: DisableProviderConfig reads the ID, the new version and the update
// time of it.
func disableOf(id string, version int64, at time.Time) session.ProviderConfig {
	return session.ProviderConfig{
		CreatedAt:    time.Time{},
		UpdatedAt:    at,
		ID:           id,
		Mode:         "",
		Issuer:       "",
		DisplayName:  "",
		ClientID:     "",
		SealedSecret: nil,
		Scopes:       nil,
		Directory:    nil, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		},
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil, Unreadable: nil,
		Version:    version + 1,
		AutoCreate: false,
		Enabled:    false,
	}
}

// signInEntry is the audit entry of a change of the provider id.
func signInEntry(id string) audit.Entry {
	e := ServerChange(now(), "sign-in-provider:"+id)
	e.Action = string(identity.ActionServerManageSignIn)

	return e
}

// writeSignInSetting writes value to the password sign-in setting of store
// in one change with guards. With no guard, the change is the raw write of a
// backup of another version or of a person.
func writeSignInSetting(t *testing.T, store setting.Store, value string, guards ...setting.Guard) error {
	t.Helper()

	reg, err := setting.NewRegistry(localuser.SettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	current, err := store.Load(t.Context(), setting.InstallationScope())
	if err != nil {
		t.Fatalf("read the settings revision: %v", err)
	}

	entry := ServerChange(now(), audit.ServerScope.String())
	entry.Action = string(identity.ActionServerManageSettings)

	_, err = store.Update(t.Context(), setting.InstallationScope(), namespace.Fence{Namespace: "", FailoverVersion: 0},
		setting.ChangeInput{
			Registry: reg, Static: nil,
			Patch:   setting.Patch{{Key: localuser.SettingEnabled, Value: value, Delete: false}},
			Entry:   entry,
			IfMatch: current.Revision, Fresh: setting.FreshStepPassed, AtMs: time.Now().UnixMilli(), Guards: guards,
		})
	if err != nil {
		return fmt.Errorf("change the password sign-in setting: %w", err)
	}

	return nil
}

// storedSignInSetting returns the database value of the password sign-in
// setting of store, or "" when it holds none.
func storedSignInSetting(t *testing.T, store setting.Store) string {
	t.Helper()

	stored, err := store.Load(t.Context(), setting.InstallationScope())
	if err != nil {
		t.Fatalf("read the settings: %v", err)
	}

	return stored.Values[localuser.SettingEnabled]
}

// providerEnabled reports whether the stored provider id exists and is
// enabled, and its version.
func providerEnabled(t *testing.T, ports signInPathPorts, id string) (bool, int64) {
	t.Helper()

	p, err := ports.providers.GetProviderConfig(t.Context(), id)
	if errors.Is(err, session.ErrProviderNotFound) {
		return false, 0
	}

	if err != nil {
		t.Fatalf("get provider %s: %v", id, err)
	}

	return p.Enabled, p.Version
}

// disableAllProviders disables each enabled stored provider. The setting is
// not "false" yet, so the rule allows each disable.
func disableAllProviders(t *testing.T, ports signInPathPorts) {
	t.Helper()

	list, err := ports.providers.ListProviderConfigs(t.Context())
	if err != nil {
		t.Fatalf("list providers: %v", err)
	}

	for i := range list {
		if !list[i].Enabled {
			continue
		}

		err := disableProvider(t.Context(), ports.providers,
			disableOf(list[i].ID, list[i].Version, now()),
			signInEntry(list[i].ID),
			signinpath.New(false, nil),
		)
		if err != nil {
			t.Fatalf("disable provider %s: %v", list[i].ID, err)
		}
	}
}

// strictGuard is the guard of the strictest rule: no identity provider of the
// configuration and no static value.
func strictGuard() signinpath.Rule {
	return signinpath.New(false, nil)
}

// testSignInPathSettings proves that the transaction of a settings change
// refuses "false" with no enabled provider and writes nothing, and that it
// allows the change with an enabled provider or a provider of the
// configuration.
func testSignInPathSettings(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	ports := signInPathPortsOf(t, newStore(t))

	createSignInProvider(t, ports, signInPathProvider, false)

	err := writeSignInSetting(t, ports.settings, "false", strictGuard())
	if !errors.Is(err, localuser.ErrNoSignInPath) {
		t.Fatalf("set false with no enabled provider = %v, want localuser.ErrNoSignInPath", err)
	}

	if got := storedSignInSetting(t, ports.settings); got != "" {
		t.Fatalf("stored value after the refusal = %q, want none", got)
	}

	configured := signinpath.New(true, nil)
	if err := writeSignInSetting(t, ports.settings, "false", configured); err != nil {
		t.Fatalf("set false with a provider of the configuration = %v, want nil", err)
	}

	if err := writeSignInSetting(t, ports.settings, "true", strictGuard()); err != nil {
		t.Fatalf("set true = %v, want nil", err)
	}

	createSignInProvider(t, ports, "second-idp", true)

	if err := writeSignInSetting(t, ports.settings, "false", strictGuard()); err != nil {
		t.Fatalf("set false with an enabled provider = %v, want nil", err)
	}

	if got := storedSignInSetting(t, ports.settings); got != "false" {
		t.Fatalf("stored value = %q, want false", got)
	}
}

// testSignInPathProviders proves that a disable, an update that disables and
// a delete of the last enabled provider are refused while the setting is
// "false", and change nothing; and that each passes when another path
// remains.
func testSignInPathProviders(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	ports := signInPathPortsOf(t, newStore(t))
	ctx := t.Context()
	strict := signinpath.New(false, nil)

	createSignInProvider(t, ports, signInPathProvider, true)

	if err := writeSignInSetting(t, ports.settings, "false", strictGuard()); err != nil {
		t.Fatalf("set false with an enabled provider = %v", err)
	}

	entry := signInEntry(signInPathProvider)
	disable := disableOf(signInPathProvider, 1, now())

	err := disableProvider(ctx, ports.providers, disable, entry, strict)
	if !errors.Is(err, localuser.ErrNoSignInPath) {
		t.Fatalf("disable the last provider = %v, want localuser.ErrNoSignInPath", err)
	}

	p, err := ports.providers.GetProviderConfig(ctx, signInPathProvider)
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}

	disabled := p
	disabled.Enabled, disabled.Version, disabled.UpdatedAt = false, p.Version+1, now()

	err = ports.providers.UpdateProviderConfig(ctx, disabled, entry, strict, allowReach)
	if !errors.Is(err, localuser.ErrNoSignInPath) {
		t.Fatalf("update the last provider to disabled = %v, want localuser.ErrNoSignInPath", err)
	}

	err = ports.providers.DeleteProviderConfig(ctx, signInPathProvider, entry, strict)
	if !errors.Is(err, localuser.ErrNoSignInPath) {
		t.Fatalf("delete the last provider = %v, want localuser.ErrNoSignInPath", err)
	}

	if enabled, version := providerEnabled(t, ports, signInPathProvider); !enabled || version != 1 {
		t.Fatalf("provider after the refusals = enabled %t, version %d; want enabled, version 1", enabled, version)
	}

	// A provider of the configuration keeps a sign-in path.
	err = disableProvider(ctx, ports.providers, disable, entry, signinpath.New(true, nil))
	if err != nil {
		t.Fatalf("disable with a provider of the configuration = %v, want nil", err)
	}

	// A static value that is not "false" keeps a sign-in path.
	err = ports.providers.DeleteProviderConfig(
		ctx,
		signInPathProvider,
		entry,
		signinpath.New(false, new("true")),
	)
	if err != nil {
		t.Fatalf("delete with the static value true = %v, want nil", err)
	}
}

// signInPathRounds is the count of races of testSignInPathConcurrent. One
// race finds a missing serialization only when the two transactions overlap,
// so the case runs many of them.
const signInPathRounds = 50

// testSignInPathConcurrent races a change of the setting to "false" with a
// disable of the last enabled provider. Each change checks the rule in its
// own transaction, so the two cannot both pass.
//
// Mutation: on PostgreSQL, remove the advisory lock of the scope @server from
// the transactions of the settings and of the providers. Under READ
// COMMITTED both writes then read the rows from before the other one, and a
// round ends with both writes passed.
func testSignInPathConcurrent(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	for round := range signInPathRounds {
		ports := signInPathPortsOf(t, newStore(t))

		createSignInProvider(t, ports, signInPathProvider, true)

		var (
			wg                   sync.WaitGroup
			settingErr, disabErr error
		)

		start := make(chan struct{})

		wg.Go(func() {
			<-start

			settingErr = writeSignInSetting(t, ports.settings, "false", strictGuard())
		})
		wg.Go(func() {
			<-start

			disabErr = disableProvider(t.Context(), ports.providers,
				disableOf(signInPathProvider, 1, now()),
				signInEntry(signInPathProvider),
				signinpath.New(false, nil),
			)
		})

		close(start)
		wg.Wait()

		if settingErr == nil && disabErr == nil {
			t.Fatalf("round %d: the setting change and the disable both passed", round)
		}

		for _, err := range []error{settingErr, disabErr} {
			if err != nil && !errors.Is(err, localuser.ErrNoSignInPath) {
				t.Fatalf("round %d: refusal = %v, want localuser.ErrNoSignInPath", round, err)
			}
		}

		enabled, _ := providerEnabled(t, ports, signInPathProvider)
		if storedSignInSetting(t, ports.settings) == "false" && !enabled {
			t.Fatalf("round %d: the setting is false and no provider is enabled", round)
		}
	}
}

// testSignInPathRestore proves that the swap refuses, as corrupt, a backup
// that holds the setting at "false" with no enabled provider, and changes
// nothing; and that the same backup passes when the configuration keeps a
// sign-in path.
func testSignInPathRestore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	cases := []struct {
		name    string
		path    setting.Guard
		wantErr error
	}{
		{name: "the strictest rule", path: nil, wantErr: localuser.ErrNoSignInPath},
		{
			name: "no provider of the configuration", path: signinpath.New(false, nil),
			wantErr: localuser.ErrNoSignInPath,
		},
		{name: "a provider of the configuration", path: signinpath.New(true, nil), wantErr: nil},
		{name: "the static value true", path: signinpath.New(false, new("true")), wantErr: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runSignInPathRestore(t, newStore, tc.path, tc.wantErr)
		})
	}
}

// runSignInPathRestore swaps in a backup that holds the setting at "false"
// with no enabled provider, under the rule path, and checks the result:
// wantErr and no change, or the swapped value.
func runSignInPathRestore(t *testing.T, newStore RestoreFactory, path setting.Guard, wantErr error) {
	t.Helper()

	r := newStagedRestoreWith(t, newStore, func(t *testing.T, s BackupStore) {
		t.Helper()

		ports := signInPathPortsOf(t, s)
		disableAllProviders(t, ports)

		// The raw write has no guard, as a backup of another version or of a
		// person.
		if err := writeSignInSetting(t, ports.settings, "false"); err != nil {
			t.Fatalf("store the raw setting row of the backup: %v", err)
		}
	})

	dst := signInPathPortsOf(t, r.dst)
	area := r.stage(t, r.held.Claim.Token)

	if err := r.dst.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	d := backup.PlainSwap(false)
	d.Guard = path

	_, err := r.staging.ApplyRestoreArea(t.Context(), r.held.Claim.Step(backup.RestoreStepSwap), area, d)

	want, swapPasses := "false", wantErr == nil
	if !swapPasses {
		want = ""
	}

	switch {
	case wantErr == nil && err != nil:
		t.Fatalf("swap = %v, want nil", err)
	case wantErr != nil && (!errors.Is(err, wantErr) || !errors.Is(err, backup.ErrCorrupt)):
		t.Fatalf("swap = %v, want %v and backup.ErrCorrupt", err, wantErr)
	default:
	}

	if got := storedSignInSetting(t, dst.settings); got != want {
		t.Fatalf("stored value after the swap = %q, want %q", got, want)
	}
}

// testSignInPathRestoreWorker runs a whole restore of a backup that holds the
// setting at "false" with no enabled provider. The restore fails with the
// text of the rule, writes one denied end entry that names the rule, and
// changes no live data.
func testSignInPathRestoreWorker(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	r.addBackupRows(t, "settings", map[string]any{
		"scope_id": string(audit.ServerScope), "key": localuser.SettingEnabled, "value": "false", "updated_at_ms": 1,
	})

	restores, _ := r.loggedService(t)
	id := r.start(t, restores, false, false)
	row := r.driveToEnd(t, restores, id)

	if row.State != backup.RestoreFailed || row.Error != localuser.ErrNoSignInPath.Error() {
		t.Fatalf("restore = %q %q, want failed with %q", row.State, row.Error, localuser.ErrNoSignInPath)
	}

	r.mustUnchanged(t)

	listing, err := r.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := listing.Entries[i]
		if strings.HasPrefix(e.Object, "restore "+row.ID.String()) && e.Outcome == audit.OutcomeDenied &&
			strings.Contains(e.Reason, localuser.ErrNoSignInPath.Error()) {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("denied end entries of restore %s that name the rule = %d, want 1", row.ID, denied)
	}
}

// disableProvider disables the provider p for a caller that is no temporary
// administrator, so the store never reports that no administrator is left.
func disableProvider(
	ctx context.Context, s session.ProviderConfigStore, p session.ProviderConfig, e audit.Entry, guard setting.Guard,
) error {
	noneLeft, err := s.DisableProviderConfig(ctx, p, e, guard)
	if noneLeft {
		return errors.Join(errNoAdministratorLeft, err)
	}

	return err
}

// errNoAdministratorLeft reports a disable with the exception of a temporary
// administrator for another caller.
var errNoAdministratorLeft = errors.New("the disable reports that no administrator is left")
