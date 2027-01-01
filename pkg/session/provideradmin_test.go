package session_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// memProviderConfigs is a ProviderConfigStore in memory. inUse lists the
// provider IDs that have principals.
type memProviderConfigs struct {
	// binder keeps the issuer of each provider ID.
	binder    *memoryProviders
	providers map[string]session.ProviderConfig
	entries   []audit.Entry
	inUse     []string
	disables  int
	// paths holds the rule of a sign-in path of each update, disable and
	// delete, in call order.
	paths []setting.Guard
}

func newMemProviderConfigs() *memProviderConfigs {
	return &memProviderConfigs{
		binder:    &memoryProviders{err: nil, issuers: map[string]string{}},
		providers: map[string]session.ProviderConfig{}, entries: nil, inUse: nil, disables: 0, paths: nil,
	}
}

func (m *memProviderConfigs) CreateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, reach reachCheck,
) error {
	if err := m.reached(ctx, reach); err != nil {
		return err
	}

	if err := p.Validate(); err != nil {
		return err
	}

	if _, ok := m.providers[p.ID]; ok {
		return session.ErrProviderExists
	}

	if err := m.bind(ctx, p); err != nil {
		return err
	}

	m.providers[p.ID] = p
	m.entries = append(m.entries, e)

	return nil
}

func (m *memProviderConfigs) GetProviderConfig(_ context.Context, id string) (session.ProviderConfig, error) {
	p, ok := m.providers[id]
	if !ok {
		return session.ProviderConfig{}, session.ErrProviderNotFound
	}

	return p, nil
}

func (m *memProviderConfigs) ListProviderConfigs(_ context.Context) ([]session.ProviderConfig, error) {
	out := make([]session.ProviderConfig, 0, len(m.providers))
	for id := range m.providers {
		out = append(out, m.providers[id])
	}

	slices.SortFunc(out, func(a, b session.ProviderConfig) int { return strings.Compare(a.ID, b.ID) })

	return out, nil
}

func (m *memProviderConfigs) UpdateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, path setting.Guard, reach reachCheck,
) error {
	m.paths = append(m.paths, path)
	old, ok := m.providers[p.ID]

	switch {
	case !ok:
		return session.ErrProviderNotFound
	case old.Version != p.Version-1:
		return session.ErrProviderChanged
	}

	if p.NeedsReach(old) {
		if err := m.reached(ctx, reach); err != nil {
			return err
		}
	}

	if err := m.bind(ctx, p); err != nil {
		return err
	}

	p.CreatedAt = old.CreatedAt
	m.providers[p.ID] = p
	m.entries = append(m.entries, e)

	return nil
}

func (m *memProviderConfigs) DisableProviderConfig(
	_ context.Context, p session.ProviderConfig, e audit.Entry, path setting.Guard,
) (bool, error) {
	id, version, updatedAt := p.ID, p.Version-1, p.UpdatedAt
	m.paths = append(m.paths, path)
	old, ok := m.providers[id]

	switch {
	case !ok:
		return false, session.ErrProviderNotFound
	case old.Version != version:
		return false, session.ErrProviderChanged
	}

	old.Enabled, old.UpdatedAt, old.Version = false, updatedAt, version+1
	m.providers[id] = old
	m.entries = append(m.entries, e)
	m.disables++

	return false, nil
}

func (m *memProviderConfigs) DeleteProviderConfig(
	_ context.Context, id string, e audit.Entry, path setting.Guard,
) error {
	m.paths = append(m.paths, path)
	if _, ok := m.providers[id]; !ok {
		return session.ErrProviderNotFound
	}

	if slices.Contains(m.inUse, id) {
		return session.InUse(id, 2)
	}

	delete(m.providers, id)
	m.entries = append(m.entries, e)

	return nil
}

// bind binds the ID of p, as the transaction of a real store does.
func (m *memProviderConfigs) bind(ctx context.Context, p session.ProviderConfig) error {
	return session.BindProviders(ctx, m.binder, []session.Provider{p.Binding()}, p.UpdatedAt)
}

var errOtherScope = errors.New("value of another scope")

// xorSealer seals by a reversible change with the scope in front, so a
// test can see that the store never holds the plaintext.
type xorSealer struct{}

func (xorSealer) Seal(_ context.Context, id string, p []byte) ([]byte, error) {
	out := []byte(id + "|")
	for _, b := range p {
		out = append(out, b^0x5a)
	}

	return out, nil
}

func (xorSealer) Open(_ context.Context, id string, c []byte) ([]byte, error) {
	rest, ok := bytes.CutPrefix(c, []byte(id+"|"))
	if !ok {
		return nil, errOtherScope
	}

	out := make([]byte, 0, len(rest))
	for _, b := range rest {
		out = append(out, b^0x5a)
	}

	return out, nil
}

type adminFixture struct {
	admin  *session.ProviderAdmin
	store  *memProviderConfigs
	binder *memoryProviders
}

func newAdminFixture(t *testing.T, static ...string) adminFixture {
	t.Helper()

	return newAdminFixtureWith(t, nil, static...)
}

// newAdminFixtureWith is newAdminFixture with the check of the LDAP providers.
func newAdminFixtureWith(
	t *testing.T,
	check func(context.Context, session.ProviderConfig) error,
	static ...string,
) adminFixture {
	t.Helper()

	store := newMemProviderConfigs()
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: store, Secrets: xorSealer{}, Now: func() time.Time { return at }, Static: static,
		Guard: nil, Logger: slog.New(slog.DiscardHandler),
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: check,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	return adminFixture{admin: admin, store: store, binder: store.binder}
}

// sessionCallerEntry is the entry of a caller with a console session.
func sessionCallerEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "corp:alice", IDPSubject: "", TokenID: "",
		Action: "server:manage-sign-in", Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes:  []audit.Change{{Key: "sessionId", Old: nil, New: "ses-1", Layer: "", TakesEffect: ""}},
		SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelConsole, Kind: "", Outcome: "",
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

func corpInput() session.ProviderInput {
	return session.ProviderInput{
		ID:           "corp",
		Mode:         "",
		Issuer:       "https://idp.example/",
		DisplayName:  "Corp",
		ClientID:     "dustpan",
		ClientSecret: "client-secret-value",
		Scopes:       []string{"profile", "email", "profile"},
		Directory:    nil, OAuth: noOAuth(),
		CASServerURL:        "",
		CASSubjectAttribute: "",
		HeaderPreset:        "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil,
		AutoCreate: true,
		Enabled:    true,
	}
}

func changeKeys(e audit.Entry) map[string]audit.Change {
	out := map[string]audit.Change{}
	for _, c := range e.Changes {
		out[c.Key] = c
	}

	return out
}

func TestProviderAdminCreate(t *testing.T) {
	t.Parallel()

	f := newAdminFixture(t)

	p, err := f.admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	checkStoredCorp(t, f, p)
	checkCreateEntry(t, f.store.entries[0])
}

// checkStoredCorp checks the stored provider corp of corpInput.
func checkStoredCorp(t *testing.T, f adminFixture, p session.ProviderConfig) {
	t.Helper()

	stored := f.store.providers["corp"]
	if bytes.Contains(stored.SealedSecret, []byte("client-secret-value")) || p.Issuer != "https://idp.example/" ||
		!slices.Equal(stored.Scopes, []string{"profile", "email"}) || stored.Version != 1 {
		t.Fatalf("stored provider = %+v, want a sealed secret, the issuer as given and two scopes", stored)
	}

	if secret, err := f.admin.ClientSecret(t.Context(), stored); err != nil || secret != "client-secret-value" {
		t.Fatalf("client secret = %q, %v; want the secret", secret, err)
	}

	if f.binder.issuers["corp"] != "https://idp.example" {
		t.Fatalf("bound issuer = %q, want the normalized issuer", f.binder.issuers["corp"])
	}
}

// checkCreateEntry checks the entry of the create of corpInput.
func checkCreateEntry(t *testing.T, e audit.Entry) {
	t.Helper()

	changes := changeKeys(e)
	if changes["sessionId"].New != "ses-1" || changes["clientSecret"].New != "set" ||
		changes["issuer"].New != "https://idp.example/" || e.Object != "sign-in-provider:corp" {
		t.Fatalf("entry = %+v, want the caller session, the values and the secret as set", e)
	}

	for _, c := range e.Changes {
		if strings.Contains(c.New, "client-secret-value") {
			t.Fatalf("entry records the client secret in %q", c.Key)
		}
	}
}

func TestProviderAdminCreateRefusals(t *testing.T) {
	t.Parallel()

	f := newAdminFixture(t, "corp")

	_, err := f.admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach)
	if !errors.Is(err, session.ErrProviderStatic) || !strings.Contains(err.Error(), "so change it there") {
		t.Fatalf("create of a static ID = %v, want ErrProviderStatic", err)
	}

	other := corpInput()
	other.ID = "beta"
	f.binder.issuers["beta"] = "https://old.example"

	_, err = f.admin.Create(t.Context(), sessionCallerEntry(), other, allowReach)
	if !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("create of an ID with another bound issuer = %v, want ErrIssuerChanged", err)
	}

	bad := corpInput()
	bad.ID, bad.ClientSecret = "gamma", ""

	_, err = f.admin.Create(t.Context(), sessionCallerEntry(), bad, allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("create with no secret = %v, want ErrInvalidProvider", err)
	}

	// The ID of the dev sign-in would let a provider compose "dev:admin".
	bad = corpInput()
	bad.ID = session.DevProviderID

	_, err = f.admin.Create(t.Context(), sessionCallerEntry(), bad, allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("create with the reserved ID = %v, want ErrInvalidProvider", err)
	}

	bad = corpInput()
	bad.ID, bad.Issuer = "delta", "not a url"

	_, err = f.admin.Create(t.Context(), sessionCallerEntry(), bad, allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("create with a bad issuer = %v, want ErrInvalidProvider", err)
	}

	if _, ok := f.binder.issuers["delta"]; ok {
		t.Fatal("a refused create bound its issuer")
	}
}

func TestProviderAdminUpdate(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newAdminFixture(t)

	if _, err := f.admin.Create(ctx, sessionCallerEntry(), corpInput(), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	name, secret, disabled := "Corp SSO", "new-secret", false

	p, _, err := f.admin.Update(ctx, sessionCallerEntry(), "corp", session.ProviderChange{
		Mode:         nil,
		Issuer:       nil,
		DisplayName:  &name,
		ClientID:     nil,
		ClientSecret: &secret,
		Scopes:       nil,
		Directory:    nil, OAuth: noOAuthChange(),
		CASServerURL:        nil,
		CASSubjectAttribute: nil,
		HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
		HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
		AutoCreate: nil,
		Enabled:    &disabled,
		Version:    1,
	}, allowReach)
	if err != nil || p.Version != 2 || p.DisplayName != name || p.Enabled {
		t.Fatalf("update = %+v, %v; want version 2, the new name, disabled", p, err)
	}

	if got, secretErr := f.admin.ClientSecret(ctx, f.store.providers["corp"]); secretErr != nil || got != secret {
		t.Fatalf("client secret after the update = %q, %v; want the new secret", got, secretErr)
	}

	checkUpdateEntry(t, f.store.entries[1], name)

	stale := session.ProviderChange{
		Mode:         nil,
		Issuer:       nil,
		DisplayName:  &name,
		ClientID:     nil,
		ClientSecret: nil,
		Scopes:       nil,
		Directory:    nil, OAuth: noOAuthChange(),
		CASServerURL:         nil,
		CASSubjectAttribute:  nil,
		HeaderPreset:         nil,
		HeaderName:           nil,
		HeaderIssuer:         nil,
		HeaderAudience:       nil,
		HeaderKeyURL:         nil,
		HeaderSignerARN:      nil,
		HeaderClientID:       nil,
		HeaderTrustedProxies: nil,
		AutoCreate:           nil,
		Enabled:              nil,
		Version:              1,
	}
	_, _, err = f.admin.Update(ctx, sessionCallerEntry(), "corp", stale, allowReach)
	if !errors.Is(err, session.ErrProviderChanged) {
		t.Fatalf("update of version 1 = %v, want ErrProviderChanged", err)
	}

	same, moved := "https://IdP.example", "https://other.example"

	for _, tc := range []struct {
		issuer *string
		want   error
	}{{&same, nil}, {&moved, session.ErrIssuerChanged}} {
		current := f.store.providers["corp"].Version
		c := session.ProviderChange{
			Mode:         nil,
			Issuer:       tc.issuer,
			DisplayName:  nil,
			ClientID:     nil,
			ClientSecret: nil,
			Scopes:       nil,
			Directory:    nil, OAuth: noOAuthChange(),
			CASServerURL:        nil,
			CASSubjectAttribute: nil,
			HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
			HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
			AutoCreate: nil,
			Enabled:    nil,
			Version:    current,
		}

		if _, _, err := f.admin.Update(ctx, sessionCallerEntry(), "corp", c, allowReach); !errors.Is(err, tc.want) {
			t.Errorf("update to the issuer %s = %v, want %v", *tc.issuer, err, tc.want)
		}
	}
}

// checkUpdateEntry checks the entry of an update that set the display
// name to name and set a new secret.
func checkUpdateEntry(t *testing.T, e audit.Entry, name string) {
	t.Helper()

	changes := changeKeys(e)
	if c := changes["displayName"]; c.Old == nil || *c.Old != "Corp" || c.New != name {
		t.Fatalf("display name change = %+v, want Corp to %s", c, name)
	}

	if c := changes["clientSecret"]; c.Old == nil || *c.Old != "set" || c.New != "set" {
		t.Fatalf("secret change = %+v, want set to set", c)
	}

	if _, ok := changes["issuer"]; ok {
		t.Fatal("the entry records an issuer that did not change")
	}
}

func TestProviderAdminDelete(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newAdminFixture(t, "static")

	if _, err := f.admin.Create(ctx, sessionCallerEntry(), corpInput(), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	f.store.inUse = []string{"corp"}

	err := f.admin.Delete(ctx, sessionCallerEntry(), "corp")
	if err == nil {
		t.Fatal("delete of a provider with principals succeeded, want ErrProviderInUse")
	}

	want := `sign-in provider "corp" has 2 principals, so disable it with PATCH and "enabled": false instead of a delete`
	if !errors.Is(err, session.ErrProviderInUse) || err.Error() != want {
		t.Fatalf("delete of a provider with principals = %v, want %q", err, want)
	}

	if err := f.admin.Delete(ctx, sessionCallerEntry(), "static"); !errors.Is(err, session.ErrProviderStatic) {
		t.Fatalf("delete of a static provider = %v, want ErrProviderStatic", err)
	}

	f.store.inUse = nil

	if err := f.admin.Delete(ctx, sessionCallerEntry(), "corp"); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// errNoKey is the error of failSealer.
var errNoKey = errors.New("no key-encryption key")

// failSealer is a SecretSealer with no key-encryption key.
type failSealer struct{}

func (failSealer) Seal(context.Context, string, []byte) ([]byte, error) {
	return nil, errNoKey
}

func (failSealer) Open(context.Context, string, []byte) ([]byte, error) {
	return nil, errNoKey
}

// TestProviderAdminCreateWithNoKeyBindsNothing proves that a create that
// fails to seal the client secret binds no issuer to the provider ID and
// stores no provider.
func TestProviderAdminCreateWithNoKeyBindsNothing(t *testing.T) {
	t.Parallel()

	store := newMemProviderConfigs()

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: store, Secrets: failSealer{}, Now: time.Now, Static: nil,
		Guard: nil, Logger: slog.New(slog.DiscardHandler),
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: nil,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	if _, err := admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach); !errors.Is(err, errNoKey) {
		t.Fatalf("create with no key-encryption key = %v, want the seal error", err)
	}

	if issuer, ok := store.binder.issuers["corp"]; ok {
		t.Fatalf("a failed create bound the issuer %q to corp, want no binding", issuer)
	}

	if _, err := store.GetProviderConfig(t.Context(), "corp"); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("get after a failed create = %v, want ErrProviderNotFound", err)
	}
}

// TestProviderAdminDisableOnlyTakesTheNarrowingWrite proves which store write
// a change takes: only a change that disables and changes nothing else takes
// the write that works in maintenance mode. A change that also sets another
// field, a new secret or the enabled flag to true takes the general write.
func TestProviderAdminDisableOnlyTakesTheNarrowingWrite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newAdminFixture(t)

	if _, err := f.admin.Create(ctx, sessionCallerEntry(), corpInput(), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	off, on, name, secret := false, true, "Corp SSO", "new-secret"

	cases := []struct {
		change       session.ProviderChange
		name         string
		wantNarrowed bool
	}{
		{
			name: "disable only",
			change: session.ProviderChange{
				Mode:         nil,
				Issuer:       nil,
				DisplayName:  nil,
				ClientID:     nil,
				ClientSecret: nil,
				Scopes:       nil,
				Directory:    nil, OAuth: noOAuthChange(),
				CASServerURL:        nil,
				CASSubjectAttribute: nil,
				HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
				HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
				AutoCreate: nil,
				Enabled:    &off,
				Version:    0,
			},
			wantNarrowed: true,
		},
		{
			name: "disable and rename",
			change: session.ProviderChange{
				Mode:         nil,
				Issuer:       nil,
				DisplayName:  &name,
				ClientID:     nil,
				ClientSecret: nil,
				Scopes:       nil,
				Directory:    nil, OAuth: noOAuthChange(),
				CASServerURL:        nil,
				CASSubjectAttribute: nil,
				HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
				HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
				AutoCreate: nil,
				Enabled:    &off,
				Version:    0,
			},
			wantNarrowed: false,
		},
		{
			name: "disable and a new secret",
			change: session.ProviderChange{
				Mode:         nil,
				Issuer:       nil,
				DisplayName:  nil,
				ClientID:     nil,
				ClientSecret: &secret,
				Scopes:       nil,
				Directory:    nil, OAuth: noOAuthChange(),
				CASServerURL:        nil,
				CASSubjectAttribute: nil,
				HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
				HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
				AutoCreate: nil,
				Enabled:    &off,
				Version:    0,
			},
			wantNarrowed: false,
		},
		{
			name: "enable",
			change: session.ProviderChange{
				Mode:         nil,
				Issuer:       nil,
				DisplayName:  nil,
				ClientID:     nil,
				ClientSecret: nil,
				Scopes:       nil,
				Directory:    nil, OAuth: noOAuthChange(),
				CASServerURL:        nil,
				CASSubjectAttribute: nil,
				HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
				HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
				AutoCreate: nil,
				Enabled:    &on,
				Version:    0,
			},
			wantNarrowed: false,
		},
	}

	for _, tc := range cases {
		before := f.store.disables

		stored, err := f.admin.Get(ctx, "corp")
		if err != nil {
			t.Fatalf("%s: get: %v", tc.name, err)
		}

		tc.change.Version = stored.Version

		if _, _, err := f.admin.Update(ctx, sessionCallerEntry(), "corp", tc.change, allowReach); err != nil {
			t.Fatalf("%s: update: %v", tc.name, err)
		}

		if got := f.store.disables - before; (got == 1) != tc.wantNarrowed {
			t.Fatalf("%s: narrowing writes = %d, want narrowed = %v", tc.name, got, tc.wantNarrowed)
		}
	}
}

// TestProviderAdminPassesTheSignInPath proves that each update, disable and
// delete gives the store the rule of a sign-in path of the configuration, so
// the store applies it in its transaction. A rule that the admin drops would
// leave the store with the zero rule.
func TestProviderAdminPassesTheSignInPath(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newMemProviderConfigs()
	path := signinpath.New(true, nil)

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: store, Secrets: xorSealer{},
		Now: time.Now, Static: nil, Guard: path, Logger: slog.New(slog.DiscardHandler),
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: nil,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	if _, err := admin.Create(ctx, sessionCallerEntry(), corpInput(), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	name, off := "Corp SSO", false

	for _, c := range []session.ProviderChange{
		{
			Mode: nil, Issuer: nil, DisplayName: &name, ClientID: nil, ClientSecret: nil, Scopes: nil,
			Directory: nil, OAuth: noOAuthChange(), CASServerURL: nil, CASSubjectAttribute: nil,
			HeaderPreset: nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
			HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil, AutoCreate: nil, Enabled: nil, Version: 1,
		},
		{
			Mode: nil, Issuer: nil, DisplayName: nil, ClientID: nil, ClientSecret: nil, Scopes: nil,
			OAuth: noOAuthChange(), CASServerURL: nil, CASSubjectAttribute: nil,
			HeaderPreset: nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
			HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil, AutoCreate: nil, Enabled: &off, Version: 2, Directory: nil,
		},
	} {
		if _, _, err := admin.Update(ctx, sessionCallerEntry(), "corp", c, allowReach); err != nil {
			t.Fatalf("update: %v", err)
		}
	}

	if err := admin.Delete(ctx, sessionCallerEntry(), "corp"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if len(store.paths) != 3 {
		t.Fatalf("the store got %d rules, want 3", len(store.paths))
	}

	for i, got := range store.paths {
		if got != path {
			t.Fatalf("rule %d = %+v, want the rule of the configuration", i, got)
		}
	}
}

// errAuditWrite is the error of a store write whose audit entry failed.
var errAuditWrite = errors.New("audit write failed")

// auditFailingConfigs is a store in memory whose writes fail as a transaction
// does whose audit entry cannot be written: they change nothing. While fail is
// false it is the store in memory.
type auditFailingConfigs struct {
	*memProviderConfigs

	fail bool
}

func (s *auditFailingConfigs) CreateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, reach reachCheck,
) error {
	if s.fail {
		return errAuditWrite
	}

	return s.memProviderConfigs.CreateProviderConfig(ctx, p, e, reach)
}

func (s *auditFailingConfigs) UpdateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, guard setting.Guard, reach reachCheck,
) error {
	if s.fail {
		return errAuditWrite
	}

	return s.memProviderConfigs.UpdateProviderConfig(ctx, p, e, guard, reach)
}

func (s *auditFailingConfigs) DisableProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, guard setting.Guard,
) (bool, error) {
	if s.fail {
		return false, errAuditWrite
	}

	return s.memProviderConfigs.DisableProviderConfig(ctx, p, e, guard)
}

func (s *auditFailingConfigs) DeleteProviderConfig(
	ctx context.Context, id string, e audit.Entry, guard setting.Guard,
) error {
	if s.fail {
		return errAuditWrite
	}

	return s.memProviderConfigs.DeleteProviderConfig(ctx, id, e, guard)
}

// alertLine is one line of the logger of a provider admin.
type alertLine struct {
	Level    string   `json:"level"`
	Msg      string   `json:"msg"`
	Provider string   `json:"provider"`
	Change   string   `json:"change"`
	Keys     []string `json:"keys"`
}

// takeAlerts returns the lines of buf and empties it. It fails when a line
// holds a client secret of the test.
func takeAlerts(t *testing.T, buf *bytes.Buffer) []alertLine {
	t.Helper()

	text := buf.String()
	buf.Reset()

	if strings.Contains(text, "client-secret-value") || strings.Contains(text, "new-secret") {
		t.Fatalf("a log line holds a client secret: %s", text)
	}

	var out []alertLine

	for line := range strings.Lines(text) {
		var a alertLine
		if err := json.Unmarshal([]byte(line), &a); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}

		out = append(out, a)
	}

	return out
}

// checkAlert fails unless lines is one WARN line about corp with the change
// kind and a changed key.
func checkAlert(t *testing.T, lines []alertLine, kind, key string) {
	t.Helper()

	if len(lines) != 1 {
		t.Fatalf("%s wrote %d log lines, want 1: %+v", kind, len(lines), lines)
	}

	a := lines[0]
	if a.Level != "WARN" || a.Msg != "sign-in provider changed" || a.Provider != "corp" || a.Change != kind {
		t.Fatalf("%s wrote %+v, want one WARN line with the provider ID and the change kind", kind, a)
	}

	if key != "" && !slices.Contains(a.Keys, key) {
		t.Fatalf("%s wrote the keys %v, want %q in them", kind, a.Keys, key)
	}
}

// alertFixture is a provider admin whose store can fail its writes and whose
// logger writes to buf.
type alertFixture struct {
	admin *session.ProviderAdmin
	store *auditFailingConfigs
	buf   *bytes.Buffer
}

func newAlertFixture(t *testing.T) alertFixture {
	t.Helper()

	buf := &bytes.Buffer{}
	store := &auditFailingConfigs{memProviderConfigs: newMemProviderConfigs(), fail: false}

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: store, Secrets: xorSealer{},
		Now: time.Now, Static: nil, Guard: nil, Logger: slog.New(slog.NewJSONHandler(buf, nil)),
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: nil,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	return alertFixture{admin: admin, store: store, buf: buf}
}

// TestProviderChangeAlert proves that each create, change, disable and delete
// of a stored provider writes one WARN line with the provider ID, the change
// kind and the changed keys, and no client secret. When the store write with
// the audit entry fails, the call returns the error, writes no line, and the
// provider stays as it was.
func TestProviderChangeAlert(t *testing.T) {
	t.Parallel()

	f := newAlertFixture(t)

	f.store.fail = true

	_, err := f.admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach)
	if !errors.Is(err, errAuditWrite) {
		t.Fatalf("create with a failed audit write = %v, want the error of the write", err)
	}

	if got := takeAlerts(t, f.buf); len(got) != 0 || len(f.store.providers) != 0 {
		t.Fatalf("a failed create wrote %+v and stored %d providers, want none", got, len(f.store.providers))
	}

	f.store.fail = false

	if _, err := f.admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	checkAlert(t, takeAlerts(t, f.buf), "create", "issuer")
	f.checkChangeAlerts(t)
	f.checkDeleteAlerts(t)
}

// checkChangeAlerts proves the alert of a change and of a disable of corp.
func (f alertFixture) checkChangeAlerts(t *testing.T) {
	t.Helper()

	name, secret, off := "Corp SSO", "new-secret", false
	none := session.ProviderChange{
		Mode:                 nil,
		Issuer:               nil,
		DisplayName:          nil,
		ClientID:             nil,
		ClientSecret:         nil,
		Scopes:               nil,
		OAuth:                noOAuthChange(),
		CASServerURL:         nil,
		CASSubjectAttribute:  nil,
		HeaderPreset:         nil,
		HeaderName:           nil,
		HeaderIssuer:         nil,
		HeaderAudience:       nil,
		HeaderKeyURL:         nil,
		HeaderSignerARN:      nil,
		HeaderClientID:       nil,
		HeaderTrustedProxies: nil,
		AutoCreate:           nil,
		Enabled:              nil,
		Version:              0, Directory: nil,
	}

	rename := none
	rename.DisplayName, rename.ClientSecret = &name, &secret

	disable := none
	disable.Enabled = &off

	for key, c := range map[string]*session.ProviderChange{"displayName": &rename, "enabled": &disable} {
		before := f.store.providers["corp"]
		c.Version = before.Version
		f.store.fail = true

		_, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", *c, allowReach)
		if !errors.Is(err, errAuditWrite) {
			t.Fatalf("change with a failed audit write = %v, want the error of the write", err)
		}

		if got := takeAlerts(t, f.buf); len(got) != 0 || !reflect.DeepEqual(f.store.providers["corp"], before) {
			t.Fatalf("a failed change wrote %+v or changed the provider", got)
		}

		f.store.fail = false

		if _, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", *c, allowReach); err != nil {
			t.Fatalf("change: %v", err)
		}

		checkAlert(t, takeAlerts(t, f.buf), "change", key)
	}
}

// checkDeleteAlerts proves the alert of a delete of corp.
func (f alertFixture) checkDeleteAlerts(t *testing.T) {
	t.Helper()

	f.store.fail = true

	if err := f.admin.Delete(t.Context(), sessionCallerEntry(), "corp"); !errors.Is(err, errAuditWrite) {
		t.Fatalf("delete with a failed audit write = %v, want the error of the write", err)
	}

	if got := takeAlerts(t, f.buf); len(got) != 0 || len(f.store.providers) != 1 {
		t.Fatalf("a failed delete wrote %+v and left %d providers, want none and 1", got, len(f.store.providers))
	}

	f.store.fail = false

	if err := f.admin.Delete(t.Context(), sessionCallerEntry(), "corp"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	checkAlert(t, takeAlerts(t, f.buf), "delete", "")
}

// TestNewProviderAdminNeedsALogger proves that a provider admin with no logger
// is refused: without one, a change of a provider would raise no alert.
func TestNewProviderAdminNeedsALogger(t *testing.T) {
	t.Parallel()

	_, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store:   newMemProviderConfigs(),
		Secrets: xorSealer{}, Now: time.Now, Static: nil, Guard: nil, Logger: nil,
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: nil,
	})
	if !errors.Is(err, session.ErrMissingDependency) {
		t.Fatalf("provider admin with no logger = %v, want ErrMissingDependency", err)
	}
}

// TestProviderAdminRepairsAnUnreadableList proves that a change of another
// setting leaves a damaged provider refused, and that a new value of the damaged
// list repairs it.
func TestProviderAdminRepairsAnUnreadableList(t *testing.T) {
	t.Parallel()

	f := newAdminFixture(t)

	if _, err := f.admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	p := f.store.providers["corp"]
	p.Scopes, p.Unreadable = []string{}, []string{session.SettingScopes}
	f.store.providers["corp"] = p

	name, scopes := "Corp SSO", []string{"email"}

	var c session.ProviderChange

	c.Version, c.DisplayName = 1, &name

	_, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", c, allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) || !strings.Contains(err.Error(), "scopes") {
		t.Fatalf("change of the name only = %v, want ErrInvalidProvider that names the scopes", err)
	}

	c.Scopes = &scopes

	got, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", c, allowReach)
	if err != nil || !got.CanSignIn() {
		t.Fatalf("change with new scopes = %+v, %v; want a provider that can sign in", got, err)
	}
}
