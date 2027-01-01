package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// writer is the caller of a write: the subject and the access token of its audit
// entry.
type writer struct {
	subject string
	token   string
}

// adminSubject is the subject of a caller that no case makes a principal.
const adminSubject = "admin"

// operator returns a caller that is no temporary administrator.
func operator() writer { return writer{subject: adminSubject, token: ""} }

// change returns the audit entry of a change of object that w makes.
func (w writer) change(object string) audit.Entry {
	e := storetest.ServerChange(caseTime(), object)
	e.Subject, e.TokenID = w.subject, w.token

	return e
}

// disableWrite is the name of the write that disables a provider.
const disableWrite = "disable of a provider"

// signInWrite is one write that takes the way to sign in of the one site
// administrator that can sign in, and not the role.
type signInWrite struct {
	// seed makes that administrator.
	seed func(t *testing.T, h LastingAdministratorHarness)
	run  func(t *testing.T, h LastingAdministratorHarness, by writer) error
	// kept fails the test when the write changed something.
	kept func(t *testing.T, h LastingAdministratorHarness)
	name string
}

// signInWrites returns each write that a person makes and that can take the way
// to sign in of an administrator.
func signInWrites() []signInWrite {
	password := seedPasswordKeeper
	corp := seeds(seedPerson("corp:keeper"), seedProvider(true))

	return []signInWrite{
		{
			name: "create of an enabled provider beside an administrator with a password",
			seed: password, kept: wantNoCorp,
			run: func(t *testing.T, h LastingAdministratorHarness, by writer) error {
				t.Helper()

				return h.Providers.CreateProviderConfig(
					t.Context(),
					corpProvider(true),
					by.change("sign-in-provider:corp"), allowReach,
				)
			},
		},
		{
			name: "enable of a provider beside an administrator with a password",
			seed: seeds(password, seedProvider(false)), kept: wantCorp(corpProvider(false)), run: updateCorp(true),
		},
		{
			name: "change that disables a provider",
			seed: corp,
			kept: wantCorp(corpProvider(true)),
			run:  updateCorp(false),
		},
		{name: disableWrite, seed: corp, kept: wantCorp(corpProvider(true)), run: disableCorp},
		{
			name: "removal of a passkey while the password does not count",
			seed: seeds(password, seedFacts("", "okta"), seedKeeperPasskey), kept: wantKeeperPasskey,
			run: func(t *testing.T, h LastingAdministratorHarness, by writer) error {
				t.Helper()

				const id = "pky-" + keeperID

				_, err := h.Store.RemovePasskey(
					t.Context(),
					keeperID,
					id,
					0,
					by.change("passkey:"+id),
				)

				return err
			},
		},
		{
			name: "password sign-in set to false with no guard of the caller",
			seed: password, kept: wantNoPasswordSetting, run: turnPasswordOff,
		},
	}
}

// RunLastingAdministratorSignIn proves that a write is refused, and changes
// nothing, when it takes the way to sign in of the last site administrator that
// can sign in. The write passes when a second administrator can sign in.
func RunLastingAdministratorSignIn(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, w := range signInWrites() {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			w.seed(t, h)

			if err := w.run(t, h, operator()); !errors.Is(err, access.ErrLastSiteAdministrator) {
				t.Fatalf("with one administrator that can sign in = %v, want access.ErrLastSiteAdministrator", err)
			}

			w.kept(t, h)
			seeds(seedOther("local:other", true), seedPasskey)(t, h)

			if err := w.run(t, h, operator()); err != nil {
				t.Fatalf("with a second administrator that can sign in: %v", err)
			}
		})
	}

	t.Run("a refused create binds no issuer to the ID", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		signInWrites()[0].seed(t, h)

		if err := createCorp(t, h, true); !errors.Is(err, access.ErrLastSiteAdministrator) {
			t.Fatalf("create an enabled provider = %v, want access.ErrLastSiteAdministrator", err)
		}

		other := corpProvider(false)
		other.Issuer = "https://other.idp.example"

		err := h.Providers.CreateProviderConfig(
			t.Context(), other, storetest.ServerChange(caseTime(), "sign-in-provider:corp"), allowReach,
		)
		if err != nil {
			t.Fatalf("create with another issuer after the refusal: %v", err)
		}
	})

	t.Run("a disabled provider takes no password", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		signInWrites()[0].seed(t, h)

		if err := createCorp(t, h, false); err != nil {
			t.Fatalf("create a disabled provider: %v", err)
		}
	})
}

// seedPerson makes the first site administrator with the subject subject.
func seedPerson(subject string) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()
		seedAdministrator(t, h, keeperID, subject, false)
	}
}

// seedPasswordKeeper makes the first site administrator: a local user with a
// password and no passkey.
func seedPasswordKeeper(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	seeds(seedPerson("local:keeper"), seedExec(
		`INSERT INTO local_users (id, principal_id, user_name, password_hash, created_by, created_at_ms)
		VALUES ('lus-keeper', 'prn-keeper', 'keeper', '$argon2id$v=19$test', 'admin', 1)`,
	))(t, h)
}

// seedKeeperPasskey gives the first administrator a passkey.
func seedKeeperPasskey(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()
	addPasskey(t, h, keeperID)
}

// nextCorp returns the next version of the provider corp.
func nextCorp(enabled bool) session.ProviderConfig {
	p := corpProvider(enabled)
	p.Version++

	return p
}

// updateCorp returns a change of the provider corp that sets the flag enabled.
func updateCorp(enabled bool) func(*testing.T, LastingAdministratorHarness, writer) error {
	return func(t *testing.T, h LastingAdministratorHarness, by writer) error {
		t.Helper()

		return h.Providers.UpdateProviderConfig(
			t.Context(), nextCorp(enabled), by.change("sign-in-provider:corp"), nil, allowReach,
		)
	}
}

// disableCorp disables the provider corp.
func disableCorp(t *testing.T, h LastingAdministratorHarness, by writer) error {
	t.Helper()

	noneLeft, err := h.Providers.DisableProviderConfig(
		t.Context(), nextCorp(false), by.change("sign-in-provider:corp"), nil,
	)
	if noneLeft {
		t.Fatal("the disable of another caller reports that no administrator is left")
	}

	return err
}

// turnPasswordOff sets the password sign-in to "false" with no guard.
func turnPasswordOff(t *testing.T, h LastingAdministratorHarness, by writer) error {
	t.Helper()

	reg, err := setting.NewRegistry(localuser.SettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	e := by.change(audit.ServerScope.String())
	e.Action = string(identity.ActionServerManageSettings)

	_, err = h.Settings.Update(
		t.Context(), setting.InstallationScope(), namespace.Fence{Namespace: "", FailoverVersion: 0},
		setting.ChangeInput{
			Registry: reg, Static: nil,
			Patch:   setting.Patch{{Key: localuser.SettingEnabled, Value: "false", Delete: false}},
			Entry:   e,
			IfMatch: 0, Fresh: setting.FreshStepPassed, AtMs: caseTime().UnixMilli(), Guards: nil,
		},
	)

	return err
}

// wantNoCorp fails when the store holds the provider corp.
func wantNoCorp(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	if _, err := h.Providers.GetProviderConfig(t.Context(), corp); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("provider after the refusal = %v, want session.ErrProviderNotFound", err)
	}
}

// wantCorp fails unless the provider corp has the version and the state of want.
func wantCorp(want session.ProviderConfig) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		p, err := h.Providers.GetProviderConfig(t.Context(), corp)
		if err != nil || p.Version != want.Version || p.Enabled != want.Enabled {
			t.Fatalf("provider after the refusal = %+v, %v, want %+v", p, err, want)
		}
	}
}

// wantKeeperPasskey fails when the first administrator has no passkey.
func wantKeeperPasskey(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	keys, err := h.Store.Passkeys(t.Context(), keeperID)
	if err != nil || len(keys) != 1 {
		t.Fatalf("passkeys after the refusal = %d, %v, want 1", len(keys), err)
	}
}

// wantNoPasswordSetting fails when the store holds a value of the password
// sign-in.
func wantNoPasswordSetting(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	stored, err := h.Settings.Load(t.Context(), setting.InstallationScope())
	if err != nil || len(stored.Values) != 0 {
		t.Fatalf("settings after the refusal = %v, %v, want none", stored.Values, err)
	}
}
