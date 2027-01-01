package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// storedFixture is the provider service of a SQLite store with the static
// provider corp, and the lookup of the sign-in routes.
type storedFixture struct {
	admin  *session.ProviderAdmin
	lookup *storedProviders
}

func newStoredFixture(t *testing.T) storedFixture {
	t.Helper()

	return newStoredFixtureWith(t, func(st providerStores) providerStores { return st })
}

// newStoredFixtureWith is newStoredFixture with a wrapper around the store
// that the provider service reads.
func newStoredFixtureWith(t *testing.T, wrap func(providerStores) providerStores) storedFixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	cfg := defaultSettings()
	cfg.namespaceStore, cfg.secretWrapper, cfg.now = st, wrapper, time.Now
	// The provider service stores a CAS server of a test, on a loopback address.
	cfg.signInLoopback = true
	cfg.oidcProviders = []OIDCProvider{{
		HTTPClient: nil, ID: "corp", DisplayName: "", Issuer: "https://corp.example", ClientID: "c", ClientSecret: "s",
		Scopes: nil, AutoCreate: true,
	}}

	admin, err := newProviderAdmin(cfg, wrap(st), "https://dustpan.example", nil)
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	lookup := newStoredProviders(&storedProvidersConfig{
		Admin:         admin,
		HTTPClient:    nil,
		TLS:           tlspolicy.Policy{},
		Now:           time.Now,
		Tickets:       ticketStoreOf(cfg),
		RootCAs:       nil,
		Base:          "https://dustpan.example",
		Loopback:      false,
		CASAllowed:    nil,
		HeaderAllowed: nil,
	})

	return storedFixture{admin: admin, lookup: lookup}
}

// adminEntry is the entry of an administrator with an access token.
func adminEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "admin", IDPSubject: "", TokenID: "", Action: "server:manage-sign-in",
		Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "test", Channel: audit.ChannelAPI, Kind: "", Outcome: "", RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// TestStoredProvidersFollowTheStore proves that the lookup of the sign-in
// routes finds an enabled stored provider, keeps its client until its
// version changes, and finds no disabled, unknown or static provider.
func TestStoredProvidersFollowTheStore(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newStoredFixture(t)

	_, err := f.admin.Create(ctx, adminEntry(), session.ProviderInput{
		ID: "beta", Mode: session.ModeOIDC, Issuer: "https://beta.example", DisplayName: "Beta", ClientID: "dustpan",
		ClientSecret: "secret", Scopes: nil, AutoCreate: true, Enabled: true,
		Directory: nil, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		}, CASServerURL: "", CASSubjectAttribute: "",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil,
	}, allowReach)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	first, ok, err := f.lookup.Provider(ctx, "beta")
	if err != nil || !ok || first.DisplayName != "Beta" || first.Stored.ID != first.ID {
		t.Fatalf("lookup = %+v, %t, %v; want the stored provider beta", first, ok, err)
	}

	again, _, againErr := f.lookup.Provider(ctx, "beta")
	if againErr != nil || again.Method != first.Method {
		t.Fatalf("a second lookup of the same version made a new client (%v)", againErr)
	}

	name := "Beta SSO"
	f.update(t, session.ProviderChange{
		Mode: nil, Issuer: nil, DisplayName: &name, ClientID: nil, ClientSecret: nil, Scopes: nil, AutoCreate: nil,
		Directory: nil, OAuth: session.OAuthChange{
			AuthorizationURL: nil, TokenURL: nil, UserinfoURL: nil, NameClaim: nil,
			UsernameClaim: nil, EmailClaim: nil,
		}, CASServerURL: nil, CASSubjectAttribute: nil,
		HeaderPreset: nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
		HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
		Enabled: nil, Version: 1,
	})

	changed, ok, err := f.lookup.Provider(ctx, "beta")
	if err != nil || !ok || changed.DisplayName != name || changed.Method == first.Method {
		t.Fatalf("lookup after a change = %+v, %t, %v; want the new name and a new client", changed, ok, err)
	}

	disabled := false
	f.update(t, session.ProviderChange{
		Mode: nil, Issuer: nil, DisplayName: nil, ClientID: nil, ClientSecret: nil, Scopes: nil, AutoCreate: nil,
		Directory: nil, OAuth: session.OAuthChange{
			AuthorizationURL: nil, TokenURL: nil, UserinfoURL: nil, NameClaim: nil,
			UsernameClaim: nil, EmailClaim: nil,
		}, CASServerURL: nil, CASSubjectAttribute: nil,
		HeaderPreset: nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
		HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
		Enabled: &disabled, Version: 2,
	})

	f.checkNoProvider(t, "beta", "none", "corp", "Not An ID")
}

// update applies c to the stored provider beta.
func (f storedFixture) update(t *testing.T, c session.ProviderChange) {
	t.Helper()

	if _, _, err := f.admin.Update(t.Context(), adminEntry(), "beta", c, allowReach); err != nil {
		t.Fatalf("update: %v", err)
	}
}

// checkNoProvider checks that the lookup finds none of ids.
func (f storedFixture) checkNoProvider(t *testing.T, ids ...string) {
	t.Helper()

	for _, id := range ids {
		if _, ok, err := f.lookup.Provider(t.Context(), id); ok || err != nil {
			t.Errorf("lookup of %q = %t, %v; want no provider", id, ok, err)
		}
	}
}

// TestStoredProvidersPlainOAuth proves that the lookup of the sign-in
// routes makes a plain OAuth 2.0 client for a stored provider in the
// oauth mode.
func TestStoredProvidersPlainOAuth(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newStoredFixture(t)

	_, err := f.admin.Create(ctx, adminEntry(), session.ProviderInput{
		ID:           "hub",
		Mode:         session.ModeOAuth,
		Issuer:       "",
		DisplayName:  "Hub",
		ClientID:     "dustpan",
		ClientSecret: "secret",
		Scopes:       []string{"read:user"},
		AutoCreate:   true,
		Enabled:      true,
		Directory:    nil,
		OAuth: session.OAuthSettings{ //nolint:gosec // Test fixture: the URLs of a provider, no credential.
			AuthorizationURL: "https://hub.example/login/oauth/authorize",
			TokenURL:         "https://hub.example/login/oauth/access_token",
			UserinfoURL:      "https://api.hub.example/user", NameClaim: "",
			UsernameClaim: "login", EmailClaim: "",
		}, CASServerURL: "", CASSubjectAttribute: "",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil,
	}, allowReach)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	got, ok, err := f.lookup.Provider(ctx, "hub")
	if err != nil || !ok || got.Stored.ID != got.ID {
		t.Fatalf("lookup = %+v, %t, %v; want the stored provider hub", got, ok, err)
	}

	if kind := got.Method.Kind(); kind != session.MethodOAuth {
		t.Fatalf("method of hub = %q, want %q", kind, session.MethodOAuth)
	}
}

// TestStoredProvidersRecreatedID proves that a provider that a delete and
// a create gave the same ID and version gets a new client: the lookup
// answers the settings of the new record, not of the old one.
func TestStoredProvidersRecreatedID(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newStoredFixture(t)
	in := session.ProviderInput{
		ID: "beta", Mode: session.ModeOIDC, Issuer: "https://beta.example", DisplayName: "Beta", ClientID: "dustpan",
		ClientSecret: "secret", Scopes: nil, AutoCreate: true, Enabled: true,
		Directory: nil, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		}, CASServerURL: "", CASSubjectAttribute: "",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil,
	}

	if _, err := f.admin.Create(ctx, adminEntry(), in, allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	first, ok, err := f.lookup.Provider(ctx, "beta")
	if err != nil || !ok || !first.AutoCreate {
		t.Fatalf("lookup = %+v, %t, %v; want beta with autoCreate", first, ok, err)
	}

	if deleteErr := f.admin.Delete(ctx, adminEntry(), "beta"); deleteErr != nil {
		t.Fatalf("delete: %v", deleteErr)
	}

	in.AutoCreate, in.ClientSecret = false, "another-secret"
	if _, createErr := f.admin.Create(ctx, adminEntry(), in, allowReach); createErr != nil {
		t.Fatalf("create again: %v", createErr)
	}

	again, ok, err := f.lookup.Provider(ctx, "beta")
	if err != nil || !ok || again.AutoCreate || again.Method == first.Method {
		t.Fatalf("lookup after a delete and a create = %+v, %t, %v; want a new client with no autoCreate",
			again, ok, err)
	}
}

// stoppedProviderStore refuses each read of a provider.
type stoppedProviderStore struct{ providerStores }

var errProviderStoreStopped = errors.New("the provider store is stopped")

// GetProviderConfig implements session.ProviderConfigStore.
func (stoppedProviderStore) GetProviderConfig(context.Context, string) (session.ProviderConfig, error) {
	var none session.ProviderConfig

	return none, errProviderStoreStopped
}

// TestStoredProviderRefusesReservedIDs proves the layer of the lookup: the
// sign-in routes find no provider with a reserved ID. The lookup refuses
// before it asks the store, so a row with that ID, such as an older version
// might have left, never signs a person in. The store of this test refuses
// each read, so a lookup that asks it gets an error.
func TestStoredProviderRefusesReservedIDs(t *testing.T) {
	t.Parallel()

	f := newStoredFixtureWith(t, func(st providerStores) providerStores {
		return stoppedProviderStore{providerStores: st}
	})

	if _, _, err := f.lookup.Provider(t.Context(), "beta"); !errors.Is(err, errProviderStoreStopped) {
		t.Fatalf("Provider(beta) = %v, want the error of the store", err)
	}

	for _, id := range []string{session.DevProviderID, "housekeeping", "identity-provider", "token"} {
		got, found, err := f.lookup.Provider(t.Context(), id)
		if err != nil || found || got.ID != "" {
			t.Errorf("Provider(%s) = %+v, found %v, %v; want no provider", id, got, found, err)
		}
	}
}

// TestStoredProvidersRefuseAModeWithNoMethod sends a stored record of each
// mode with no sign-in method, straight to the build of a provider, as if the
// validation of the store had let it through. The build refuses it before
// it opens the client secret, and never builds the client of another mode.
func TestStoredProvidersRefuseAModeWithNoMethod(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)

	// The header mode has a method, and the build refuses a record with no header
	// settings.
	for mode, want := range map[session.ProviderMode]error{
		session.ModeSAML: session.ErrInvalidProvider, session.ModeLDAP: session.ErrInvalidProvider,
		session.ModeHeader: session.ErrInvalidProvider, "": session.ErrInvalidProvider,
		"kerberos": session.ErrInvalidProvider,
	} {
		p := session.ProviderConfig{
			CreatedAt: time.Now(), UpdatedAt: time.Now(), ID: "beta", Mode: mode, Issuer: "https://beta.example",
			DisplayName: "Beta", ClientID: "dustpan", SealedSecret: nil, Scopes: nil, AutoCreate: true,
			Enabled: true, Version: 1, Directory: nil, OAuth: session.OAuthSettings{
				AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "",
				UsernameClaim: "", EmailClaim: "",
			}, CASServerURL: "", CASSubjectAttribute: "",
			HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
			HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil, Unreadable: nil,
		}

		got, err := f.lookup.build(t.Context(), &p)
		if !errors.Is(err, want) || got.Method != nil || got.Header != nil {
			t.Fatalf("build of mode %q = %+v, %v, want %v", mode, got, err, want)
		}
	}
}

// TestStoredProviderSwitchFailsClosed checks the switch of a stored
// provider that its method reads: on for an enabled provider, off for a
// disabled or unknown one, and an error when the store cannot answer.
func TestStoredProviderSwitchFailsClosed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newStoredFixture(t)

	_, err := f.admin.Create(ctx, adminEntry(), session.ProviderInput{
		ID:           "beta",
		Mode:         session.ModeOIDC,
		Issuer:       "https://beta.example",
		DisplayName:  "Beta",
		ClientID:     "dustpan",
		ClientSecret: "secret",
		Scopes:       nil,
		AutoCreate:   true,
		Enabled:      true,
		Directory:    nil,
		OAuth: session.OAuthSettings{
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
		HeaderTrustedProxies: nil,
	}, allowReach)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if on, err := enabledOf(f.admin, "beta")(ctx); !on || err != nil {
		t.Fatalf("switch of an enabled provider = %v, %v, want on", on, err)
	}

	if on, err := enabledOf(f.admin, "gone")(ctx); on || err != nil {
		t.Fatalf("switch of an unknown provider = %v, %v, want off", on, err)
	}

	off := false
	f.update(t, session.ProviderChange{
		Mode: nil, Issuer: nil, DisplayName: nil, ClientID: nil, ClientSecret: nil, Scopes: nil, AutoCreate: nil,
		Directory: nil, OAuth: session.OAuthChange{
			AuthorizationURL: nil, TokenURL: nil, UserinfoURL: nil, NameClaim: nil,
			UsernameClaim: nil, EmailClaim: nil,
		}, CASServerURL: nil, CASSubjectAttribute: nil,
		HeaderPreset: nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
		HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
		Enabled: &off, Version: 1,
	})

	if on, err := enabledOf(f.admin, "beta")(ctx); on || err != nil {
		t.Fatalf("switch of a disabled provider = %v, %v, want off", on, err)
	}
}

// damagedScopes is a store that shows each provider with scopes that it cannot
// decode.
type damagedScopes struct{ providerStores }

func (s damagedScopes) GetProviderConfig(ctx context.Context, id string) (session.ProviderConfig, error) {
	p, err := s.providerStores.GetProviderConfig(ctx, id)
	p.Scopes, p.Unreadable = []string{}, []string{session.SettingScopes}

	return p, err
}

// TestStoredProviderWithDamagedScopesIsOff proves that the lookup builds no
// client for a provider with a list that the store cannot decode.
func TestStoredProviderWithDamagedScopesIsOff(t *testing.T) {
	t.Parallel()

	f := newStoredFixtureWith(t, func(st providerStores) providerStores { return damagedScopes{st} })

	var in session.ProviderInput

	in.ID, in.Mode, in.Issuer, in.DisplayName = "beta", session.ModeOIDC, "https://beta.example", "Beta"
	in.ClientID, in.ClientSecret, in.Enabled = "dustpan", "secret", true

	if _, err := f.admin.Create(t.Context(), adminEntry(), in, allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, found, err := f.lookup.Provider(t.Context(), "beta")
	if !errors.Is(err, session.ErrMethodUnavailable) || found || got.Method != nil {
		t.Fatalf("lookup = %+v, %t, %v; want ErrMethodUnavailable and no method", got, found, err)
	}
}
