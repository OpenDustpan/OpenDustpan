package dustpan_test

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/devcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// newEveryModuleServer builds a server with every optional module turned on:
// jobs, runners, profiles, the registry, saved views, durable operations and the stores of
// idempotency. The description of the API holds all of them.
func newEveryModuleServer(t *testing.T) *dustpan.Server {
	t.Helper()

	return newModuleServer(t, dustpan.WithLDAPProvider(describedLDAPProvider()))
}

// describedLDAPProvider is an LDAP provider that mounts the route of the
// password sign-in of a provider. The server checks its settings and opens no
// connection until a sign-in.
func describedLDAPProvider() dustpan.LDAPProvider {
	return dustpan.LDAPProvider{
		RootCAs:                   nil,
		CAFile:                    "",
		AllowedRanges:             nil,
		ID:                        "corp-ldap",
		DisplayName:               "Corp",
		URL:                       "ldaps://ldap.example.org",
		BindDN:                    "cn=dustpan,ou=services,dc=example,dc=org",
		BindPassword:              session.NewPassword("service-password"),
		BaseDN:                    "ou=people,dc=example,dc=org",
		UserFilter:                "(&(objectClass=person)(uid={user}))",
		UserNameAttribute:         "uid",
		EmailAttribute:            "mail",
		NameAttribute:             "cn",
		Subject:                   "entryUUID",
		DisabledAttribute:         "",
		Groups:                    "off",
		GroupBaseDN:               "",
		GroupFilter:               "",
		GroupMemberAttribute:      "",
		GroupMemberOfAttribute:    "",
		GroupNameAttribute:        "",
		DisabledValues:            nil,
		DisabledMask:              0,
		StartTLS:                  false,
		AutoCreate:                true,
		SubjectFailureLimit:       5,
		SubjectFailureLimitSource: "default",
	}
}

// newDevModuleServer builds the server of newEveryModuleServer with the
// installation kind dev and the dev sign-in, which adds the route of the
// one-time code.
func newDevModuleServer(t *testing.T) *dustpan.Server {
	t.Helper()

	code, _, err := devcode.Make(nil)
	if err != nil {
		t.Fatalf("make code: %v", err)
	}

	return newModuleServer(t, dustpan.WithInstallationKind(installation.KindDev), devSignInOption(t, code))
}

// newModuleServer builds the server of newEveryModuleServer with more
// options.
func newModuleServer(t *testing.T, extra ...dustpan.Option) *dustpan.Server {
	t.Helper()

	// The hold release service requires the single transactional handle
	// used in production. Separate store options do not activate it.
	opts := append([]dustpan.Option{dustpan.WithPublicURL("https://dustpan.example")}, extra...)
	srv, _ := newBuiltinSQLiteServer(t, filepath.Join(t.TempDir(), "dustpan.db"), opts...)
	return srv
}

// newModuleServerOn is newModuleServer over the ports p.
func newModuleServerOn(t *testing.T, p ports, extra ...dustpan.Option) *dustpan.Server {
	t.Helper()

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn), moduleOptions(t, p.st)...)
	opts = append(opts, dustpan.WithSettings(p.st.SettingStore(), settingtest.Declarations(), nil))
	opts = append(opts, extra...)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return srv
}

// moduleOptions returns the option of each optional module, with its store in
// st.
func moduleOptions(t *testing.T, st *sqlite.Store) []dustpan.Option {
	t.Helper()

	return []dustpan.Option{
		dustpan.WithDurableStore(st.DurableOperations()),
		dustpan.WithAgreementStore(st),
		dustpan.WithJobStore(st.Jobs()),
		dustpan.WithDriftStore(st.DriftResults()),
		dustpan.WithChangeOrderStore(st),
		dustpan.WithTriggerStore(st.Triggers(), st.TriggerLimits()),
		dustpan.WithUnitSettingsStore(st.UnitSettings()),
		dustpan.WithRunners(st.Runners()),
		dustpan.WithSourceFilters(st.SourceFilters()),
		dustpan.WithTrustRules(st.TrustRules()),
		dustpan.WithSelfServiceBlueprints(st.SelfServiceBlueprints()),
		dustpan.WithSavedViewStore(st.SavedViews()),
		dustpan.WithProfileStore(st.Profiles()),
		dustpan.WithProfileSessions(st.ProfileSessions()),
		dustpan.WithProfileAttachments(st.ProfileAttachments()),
		dustpan.WithIssuerStore(st.Issuer()),
		dustpan.WithGitHostStore(st.GitHost()),
		dustpan.WithRegistry(st.Registry(), st.RegistryKeys()),
		dustpan.WithSinkStore(st.NotificationSinks()),
		dustpan.WithIdempotencyStore(st.Idempotency(testWrapper(t))),
		dustpan.WithPublicURL("https://dustpan.example"),
	}
}
