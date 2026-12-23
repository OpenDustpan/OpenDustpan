package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// LastingAdministratorHarness is what RunLastingAdministrator needs: a store,
// and a function that runs one statement that both SQL dialects take. The
// cases seed records that only a sign-in or a host command makes.
type LastingAdministratorHarness struct {
	Store     BreakGlassWriteStore
	Providers session.ProviderConfigStore
	Exec      func(t *testing.T, statement string)
}

// The persons of the cases: keeperID can always sign in, otherID has the state
// of the case.
const (
	keeperID = "prn-keeper"
	otherID  = "prn-other"
)

// lastingCase is one state of the second site administrator. refused tells
// whether the disable of the first one is then refused.
type lastingCase struct {
	seed    func(t *testing.T, h LastingAdministratorHarness)
	name    string
	refused bool
}

// lastingCases returns the states of the second site administrator.
func lastingCases() []lastingCase {
	return append(lastingPersonCases(), lastingLocalCases()...)
}

// lastingPersonCases are the cases of a person of an identity provider, of a
// temporary administrator and of a break-glass account.
func lastingPersonCases() []lastingCase {
	return []lastingCase{
		{
			name:    "a person of a provider that the store does not know",
			refused: false,
			seed:    seedOther("corp:zoe", false),
		},
		{
			name: "a person of an enabled provider", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedProvider("corp", true)),
		},
		{
			name: "a person of a disabled provider", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedProvider("corp", false)),
		},
		{
			name: "a person of another provider with a longer ID", refused: false,
			seed: seeds(seedOther("corp2:zoe", false), seedProvider("corp", false)),
		},
		{
			name: "a person of a disabled provider with a passkey", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedProvider("corp", false), seedPasskey),
		},
		{
			name: "a temporary administrator", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedExec(`INSERT INTO temp_admins
				(principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
				VALUES ('prn-other', 'corp:zoe', 9000000000000, 1, 'host', 'recovery')`)),
		},
		{
			name: "a role with an end", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedExec(
				`UPDATE grants SET expires_at_ms = 9000000000000 WHERE subject_id = 'prn-other'`,
			)),
		},
		{
			name: "a role with a condition", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedExec(
				`UPDATE grants SET condition = '{}' WHERE subject_id = 'prn-other'`,
			)),
		},
		{
			name: "a role through a group", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedGroupRole),
		},
		{
			name: "a role through a group with an end", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedGroupRole, seedExec(
				`UPDATE grants SET expires_at_ms = 9000000000000 WHERE subject_kind = 'group'`,
			)),
		},
		{
			name: "a break-glass account with a password and no passkey", refused: true,
			seed: seeds(seedOther("local:other", true), seedLocalUser("$argon2id$v=19$test")),
		},
		{name: "a break-glass account with no passkey", refused: true, seed: seedOther("local:other", true)},
		{
			name: "a break-glass account with a passkey", refused: false,
			seed: seeds(seedOther("local:other", true), seedPasskey),
		},
		{
			name: "a break-glass account with a suspended passkey", refused: true,
			seed: seeds(seedOther("local:other", true), seedPasskey, seedExec(
				`UPDATE passkeys SET suspended_at_ms = 1 WHERE principal_id = 'prn-other'`,
			)),
		},
	}
}

// lastingLocalCases are the cases of a local user.
func lastingLocalCases() []lastingCase {
	password := seeds(seedOther("local:other", false), seedLocalUser("$argon2id$v=19$test"))

	return []lastingCase{
		{name: "a local user with a password", refused: false, seed: password},
		{
			name: "a local user with a password while the password sign-in is off", refused: true,
			seed: seeds(password, seedPasswordSignIn("false")),
		},
		{
			name: "a local user with a password while a provider turns the password sign-in off", refused: true,
			seed: seeds(password, seedProvider("corp", true)),
		},
		{
			name: "a local user with a password while the password sign-in is on beside a provider", refused: false,
			seed: seeds(password, seedProvider("corp", true), seedPasswordSignIn("true")),
		},
		{
			name: "a local user with no password and no passkey", refused: true,
			seed: seeds(seedOther("local:other", false), seedLocalUser("")),
		},
		{
			name: "a local user with a passkey while the password sign-in is off", refused: false,
			seed: seeds(seedOther("local:other", false), seedLocalUser(""), seedPasskey, seedPasswordSignIn("false")),
		},
	}
}

// RunLastingAdministrator proves who counts as the site administrator that
// must remain: a person who can sign in and whose role has no end.
func RunLastingAdministrator(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, tc := range lastingCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seedAdministrator(t, h, keeperID, "keeper-idp:keeper", false)
			tc.seed(t, h)

			err := disableAdministrator(t, h, keeperID)
			if tc.refused != errors.Is(err, access.ErrLastSiteAdministrator) || (!tc.refused && err != nil) {
				t.Fatalf("disable of the first administrator = %v, want refused %v", err, tc.refused)
			}

			got, err := h.Store.GetPrincipal(t.Context(), keeperID)
			if err != nil || got.DisabledAt.IsZero() != tc.refused {
				t.Fatalf("first administrator = %+v, %v, want enabled %v", got, err, tc.refused)
			}
		})
	}

	t.Run("with no lasting administrator, the end of one of two holders passes", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		seedAdministrator(t, h, keeperID, "corp:keeper", false)
		seedOther("corp:zoe", false)(t, h)
		h.Exec(t, `UPDATE grants SET expires_at_ms = 9000000000000`)

		if err := disableAdministrator(t, h, keeperID); err != nil {
			t.Fatalf("disable of one of two holders: %v", err)
		}

		if err := disableAdministrator(t, h, otherID); !errors.Is(err, access.ErrLastSiteAdministrator) {
			t.Fatalf("disable of the last holder = %v, want access.ErrLastSiteAdministrator", err)
		}
	})
}

// disableAdministrator disables the person id with no check of the caller.
func disableAdministrator(t *testing.T, h LastingAdministratorHarness, id string) error {
	t.Helper()

	return h.Store.DisablePrincipal(t.Context(), id, ServerChange(now(), "principal:"+id))
}

// seeds runs each seed in order.
func seeds(all ...func(*testing.T, LastingAdministratorHarness)) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		for _, seed := range all {
			seed(t, h)
		}
	}
}

// seedOther makes the second site administrator.
func seedOther(subject string, breakGlass bool) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()
		seedAdministrator(t, h, otherID, subject, breakGlass)
	}
}

// seedExec runs one statement.
func seedExec(statement string) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()
		h.Exec(t, statement)
	}
}

// seedAdministrator makes the person id with the role site-administrator.
func seedAdministrator(t *testing.T, h LastingAdministratorHarness, id, subject string, breakGlass bool) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{}, ID: id, Subject: subject, DisplayName: id,
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: breakGlass,
	}

	if err := h.Store.CreatePrincipal(t.Context(), p, ServerChange(now(), "principal:"+id)); err != nil {
		t.Fatalf("create the person %q: %v", id, err)
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: now(), Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	err := h.Store.CreateGrant(t.Context(), grant, fence, ServerChange(now(), "grant:grt-"+id), nil)
	if err != nil {
		t.Fatalf("give %q the role: %v", id, err)
	}
}

// seedGroupRole moves the role of the second administrator to a group that
// holds the person as its one member.
func seedGroupRole(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	for _, statement := range []string{
		`INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
			VALUES ('grp-admins', 'admins', 'admins', 1, 1)`,
		`INSERT INTO group_members (group_id, principal_id, added_at_ms) VALUES ('grp-admins', 'prn-other', 1)`,
		`UPDATE grants SET subject = 'group:grp-admins', subject_kind = 'group', subject_id = 'grp-admins'
			WHERE subject_id = 'prn-other'`,
	} {
		h.Exec(t, statement)
	}
}

// seedPasskey gives the second administrator a passkey.
func seedPasskey(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	key := mfa.Passkey{
		CreatedAt: now(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-other", PersonID: otherID,
		Name: "key", CredentialID: []byte("credential-other"), PublicKey: mfatest.ValidPublicKey(), Transports: nil,
		AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if err := h.Store.AddPasskey(t.Context(), key, ServerChange(now(), "passkey:pky-other")); err != nil {
		t.Fatalf("add the passkey: %v", err)
	}
}

// seedLocalUser makes the second administrator a local user with the password
// hash hash, or with no password for an empty one.
func seedLocalUser(hash string) func(*testing.T, LastingAdministratorHarness) {
	return seedExec(`INSERT INTO local_users (id, principal_id, user_name, password_hash, created_by, created_at_ms)
		VALUES ('lus-other', 'prn-other', 'other', '` + hash + `', 'admin', 1)`)
}

// seedPasswordSignIn stores the setting of the password sign-in.
func seedPasswordSignIn(value string) func(*testing.T, LastingAdministratorHarness) {
	return seedExec(`INSERT INTO settings (scope_id, key, value, updated_at_ms)
		VALUES ('@server', 'signIn.localPassword.enabled', '` + value + `', 1)`)
}

// seedProvider stores the identity provider id.
func seedProvider(id string, enabled bool) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		p := session.ProviderConfig{
			CreatedAt:    now(),
			UpdatedAt:    now(),
			ID:           id,
			Mode:         session.ModeOIDC,
			Issuer:       "https://" + id + ".idp.example",
			DisplayName:  id,
			ClientID:     "dustpan",
			SealedSecret: []byte("sealed"),
			Scopes:       []string{"profile"},
			OAuth: session.OAuthSettings{
				AuthorizationURL: "", TokenURL: "", UserinfoURL: "", SubjectClaim: "", NameClaim: "", UsernameClaim: "",
				EmailClaim: "",
			},
			Version:    1,
			AutoCreate: true,
			Enabled:    enabled,
		}

		if err := h.Providers.CreateProviderConfig(
			t.Context(),
			p,
			ServerChange(now(), "sign-in-provider:"+id),
		); err != nil {
			t.Fatalf("create the provider %q: %v", id, err)
		}
	}
}
