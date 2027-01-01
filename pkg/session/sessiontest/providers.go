package sessiontest

import (
	"bytes"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// providerEntry returns a valid audit entry of a change of the sign-in
// provider id at the time when.
func providerEntry(id string, when time.Time) audit.Entry {
	e := entry("ses-x", when)
	e.Action = "server:manage-sign-in"
	e.Object = "sign-in-provider:" + id

	return e
}

// noOAuth returns the empty OAuth settings of a provider in the OIDC mode.
func noOAuth() session.OAuthSettings {
	return session.OAuthSettings{
		AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
		EmailClaim: "",
	}
}

// newProviderConfig returns a valid provider id, made and changed at
// minute 5.
func newProviderConfig(id string) session.ProviderConfig {
	return session.ProviderConfig{
		CreatedAt:    at(5),
		UpdatedAt:    at(5),
		ID:           id,
		Mode:         session.ModeOIDC,
		Issuer:       "https://" + id + ".idp.example",
		DisplayName:  "Provider " + id,
		ClientID:     "dustpan-" + id,
		SealedSecret: []byte("sealed secret of " + id),
		Scopes:       []string{"profile", "email"},
		OAuth:        noOAuth(), CASServerURL: "", CASSubjectAttribute: "",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil,
		Unreadable: nil,
		Directory:  nil,
		Version:    1,
		AutoCreate: true,
		Enabled:    true,
	}
}

func equalProviderConfig(t *testing.T, got, want session.ProviderConfig) {
	t.Helper()

	if !sameProviderTimes(got, want) || got.ID != want.ID || !sameProviderMode(got, want) ||
		got.Issuer != want.Issuer || got.DisplayName != want.DisplayName || got.ClientID != want.ClientID ||
		!bytes.Equal(got.SealedSecret, want.SealedSecret) || !slices.Equal(got.Scopes, want.Scopes) ||
		got.Version != want.Version || got.AutoCreate != want.AutoCreate || got.Enabled != want.Enabled {
		t.Fatalf("provider = %+v, want %+v", got, want)
	}
}

// sameProviderMode reports whether got and want have the same mode and the same
// settings of the mode.
func sameProviderMode(got, want session.ProviderConfig) bool {
	return reflect.DeepEqual(got.Directory, want.Directory) && got.Mode == want.Mode && got.OAuth == want.OAuth &&
		got.CASServerURL == want.CASServerURL && got.CASSubjectAttribute == want.CASSubjectAttribute &&
		sameProviderHeader(got, want)
}

// sameProviderHeader reports whether got and want have the same settings of a
// trusted header.
func sameProviderHeader(got, want session.ProviderConfig) bool {
	return got.HeaderPreset == want.HeaderPreset && got.HeaderName == want.HeaderName &&
		got.HeaderIssuer == want.HeaderIssuer && got.HeaderAudience == want.HeaderAudience &&
		got.HeaderKeyURL == want.HeaderKeyURL && got.HeaderSignerARN == want.HeaderSignerARN &&
		got.HeaderClientID == want.HeaderClientID && slices.Equal(got.HeaderTrustedProxies, want.HeaderTrustedProxies)
}

// sameProviderTimes reports whether got and want have the same creation
// and update times.
func sameProviderTimes(got, want session.ProviderConfig) bool {
	return got.CreatedAt.Equal(want.CreatedAt) && got.UpdatedAt.Equal(want.UpdatedAt)
}

// newOAuthProviderConfig returns a valid provider id in the OAuth mode,
// made and changed at minute 5.
func newOAuthProviderConfig(id string) session.ProviderConfig {
	p := newProviderConfig(id)
	p.Mode, p.Issuer = session.ModeOAuth, ""
	p.OAuth = session.OAuthSettings{
		AuthorizationURL: "https://" + id + ".example/login/oauth/authorize",
		TokenURL:         "https://" + id + ".example/login/oauth/access_token",
		UserinfoURL:      "https://api." + id + ".example/user", NameClaim: "name",
		UsernameClaim: "login", EmailClaim: "email",
	}

	return p
}

// testProviderOAuthRoundTrip proves that a provider in the OAuth mode
// keeps its mode, its empty issuer, its endpoints and its claims, through
// a create, an update and a list.
func testProviderOAuthRoundTrip(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	hub := newOAuthProviderConfig("hub")
	mustCreateProvider(t, s, hub)

	got, err := s.GetProviderConfig(ctx, "hub")
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}

	equalProviderConfig(t, got, hub)

	hub.Version, hub.UpdatedAt, hub.OAuth.NameClaim = 2, at(6), "display_name"
	updateErr := s.UpdateProviderConfig(ctx, hub, providerEntry("hub", at(6)), nil, allowReach)
	if updateErr != nil {
		t.Fatalf("update: %v", updateErr)
	}

	list, err := s.ListProviderConfigs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v; want hub", list, err)
	}

	equalProviderConfig(t, list[0], hub)
}

// testProviderCASRoundTrip proves that a provider in the CAS mode keeps its CAS
// settings, and stays with no client ID and no client secret, through a
// create, an update and a list. A create with no subject attribute stores
// nothing.
func testProviderCASRoundTrip(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	campus := newProviderConfig("campus")
	campus.Mode, campus.Issuer, campus.ClientID = session.ModeCAS, "", ""
	campus.SealedSecret, campus.Scopes = nil, []string{}
	campus.CASServerURL, campus.CASSubjectAttribute = "https://cas.example/cas", ""

	err := s.CreateProviderConfig(ctx, campus, providerEntry("campus", at(5)), allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("create with no subject attribute = %v, want ErrInvalidProvider", err)
	}

	if _, getErr := s.GetProviderConfig(ctx, "campus"); !errors.Is(getErr, session.ErrProviderNotFound) {
		t.Fatalf("get after a refused create = %v, want ErrProviderNotFound", getErr)
	}

	campus.CASServerURL, campus.CASSubjectAttribute = "https://cas.example/cas", "employeeNumber"
	mustCreateProvider(t, s, campus)

	got, err := s.GetProviderConfig(ctx, "campus")
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}

	equalProviderConfig(t, got, campus)

	campus.Version, campus.UpdatedAt, campus.DisplayName = 2, at(6), "Campus"
	campus.CASServerURL, campus.CASSubjectAttribute = "https://cas.example/cas/", "employeeNumber"

	updateErr := s.UpdateProviderConfig(ctx, campus, providerEntry("campus", at(6)), nil, allowReach)
	if updateErr != nil {
		t.Fatalf("update: %v", updateErr)
	}

	list, err := s.ListProviderConfigs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v; want campus", list, err)
	}

	equalProviderConfig(t, list[0], campus)
}

// testProviderHeaderRoundTrip proves that a provider in the header mode keeps
// each of its settings, with the order of its proxies, through a create, an
// update and a list. A create with no proxy stores nothing, and an update to
// another issuer is refused.
func testProviderHeaderRoundTrip(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	iap := newProviderConfig("iap")
	iap.Mode, iap.Issuer, iap.ClientID = session.ModeHeader, "", ""
	iap.SealedSecret, iap.Scopes = nil, []string{}
	iap.HeaderPreset, iap.HeaderName = session.HeaderPresetAWSALB, "X-Amzn-Oidc-Data"
	iap.HeaderIssuer, iap.HeaderClientID = "https://idp.example", "app"
	iap.HeaderKeyURL = "https://public-keys.auth.elb.eu-west-1.amazonaws.com/"
	iap.HeaderSignerARN = "arn:aws:elasticloadbalancing:eu-west-1:111122223333:loadbalancer/app/test/50dc6c495c0c9188"

	err := s.CreateProviderConfig(ctx, iap, providerEntry("iap", at(5)), allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("create with no proxy = %v, want ErrInvalidProvider", err)
	}

	if _, getErr := s.GetProviderConfig(ctx, "iap"); !errors.Is(getErr, session.ErrProviderNotFound) {
		t.Fatalf("get after a refused create = %v, want ErrProviderNotFound", getErr)
	}

	iap.HeaderTrustedProxies = []netip.Prefix{
		netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("10.0.0.5/32"),
	}
	mustCreateProvider(t, s, iap)

	got, err := s.GetProviderConfig(ctx, "iap")
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}

	equalProviderConfig(t, got, iap)

	moved := iap
	moved.Version, moved.UpdatedAt = 2, at(6)
	moved.HeaderIssuer = "https://other.example"

	err = s.UpdateProviderConfig(ctx, moved, providerEntry("iap", at(6)), nil, allowReach)
	if !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("update to another issuer = %v, want ErrIssuerChanged", err)
	}

	iap.Version, iap.UpdatedAt = 2, at(6)
	iap.HeaderClientID = "other-app"
	iap.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}

	if err = s.UpdateProviderConfig(ctx, iap, providerEntry("iap", at(6)), nil, allowReach); err != nil {
		t.Fatalf("update: %v", err)
	}

	custom := newProviderConfig("proxy")
	custom.Mode, custom.Issuer, custom.ClientID = session.ModeHeader, "", ""
	custom.SealedSecret, custom.Scopes = nil, []string{}
	custom.HeaderPreset, custom.HeaderName, custom.HeaderAudience = session.HeaderPresetCustom, "X-Auth-Token", "dustpan"
	custom.HeaderIssuer, custom.HeaderKeyURL = "proxy.example", "https://proxy.example/jwks.json"
	custom.HeaderTrustedProxies = iap.HeaderTrustedProxies
	mustCreateProvider(t, s, custom)

	list, err := s.ListProviderConfigs(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v; want iap and proxy", list, err)
	}

	equalProviderConfig(t, list[0], iap)
	equalProviderConfig(t, list[1], custom)
}

func mustCreateProvider(t *testing.T, s Store, p session.ProviderConfig) {
	t.Helper()

	if err := s.CreateProviderConfig(t.Context(), p, providerEntry(p.ID, p.CreatedAt), allowReach); err != nil {
		t.Fatalf("create provider %s: %v", p.ID, err)
	}
}

func testProviderRoundTrip(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	list, err := s.ListProviderConfigs(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("list with no provider = %#v, %v; want an empty list", list, err)
	}

	corp, beta := newProviderConfig("corp"), newProviderConfig("beta")
	corp.Scopes, corp.AutoCreate = nil, false

	mustCreateProvider(t, s, corp)
	mustCreateProvider(t, s, beta)

	got, err := s.GetProviderConfig(ctx, "corp")
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}

	corp.Scopes = []string{}
	equalProviderConfig(t, got, corp)

	list, err = s.ListProviderConfigs(ctx)
	if err != nil || len(list) != 2 || list[0].ID != "beta" || list[1].ID != "corp" {
		t.Fatalf("list = %+v, %v; want beta and corp in that order", list, err)
	}

	equalProviderConfig(t, list[0], beta)

	if err := s.CreateProviderConfig(ctx, beta, providerEntry("beta", at(6)), allowReach); !errors.Is(
		err, session.ErrProviderExists,
	) {
		t.Fatalf("second create = %v, want ErrProviderExists", err)
	}

	if _, err := s.GetProviderConfig(ctx, "none"); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("get of an unknown provider = %v, want ErrProviderNotFound", err)
	}
}

func testProviderRefusesInvalid(t *testing.T, s Store) {
	t.Helper()

	bad := newProviderConfig("corp")
	bad.SealedSecret = nil

	if err := s.CreateProviderConfig(t.Context(), bad, providerEntry("corp", at(5)), allowReach); !errors.Is(
		err, session.ErrInvalidProvider,
	) {
		t.Fatalf("create with no secret = %v, want ErrInvalidProvider", err)
	}

	if _, err := s.GetProviderConfig(t.Context(), "corp"); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("get after a refused create = %v, want ErrProviderNotFound", err)
	}

	for _, id := range []string{
		session.DevProviderID, session.LocalProviderID, "housekeeping", "namespace-principal", "identity-provider", "scim-token", "sign-in",
		"system", "token",
	} {
		err := s.CreateProviderConfig(t.Context(), newProviderConfig(id), providerEntry(id, at(5)), allowReach)
		if !errors.Is(err, session.ErrInvalidProvider) {
			t.Errorf("create with the reserved ID %q = %v, want ErrInvalidProvider", id, err)
		}
	}
}

// testProviderUpdate proves the version check of an update: the next
// version replaces the provider and keeps its creation time, and another
// version changes nothing.
func testProviderUpdate(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	corp := newProviderConfig("corp")
	mustCreateProvider(t, s, corp)

	changed := corp
	changed.CreatedAt = at(1)
	changed.UpdatedAt = at(7)
	changed.DisplayName = "Corp SSO"
	changed.SealedSecret = []byte("sealed new secret")
	changed.Scopes = []string{"groups"}
	changed.Enabled = false
	changed.Version = 2

	if err := s.UpdateProviderConfig(ctx, changed, providerEntry("corp", at(7)), nil, allowReach); err != nil {
		t.Fatalf("update: %v", err)
	}

	got, err := s.GetProviderConfig(ctx, "corp")
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	want := changed
	want.CreatedAt = corp.CreatedAt
	equalProviderConfig(t, got, want)

	stale := changed
	stale.DisplayName = "Stale"

	staleErr := s.UpdateProviderConfig(ctx, stale, providerEntry("corp", at(8)), nil, allowReach)
	if !errors.Is(staleErr, session.ErrProviderChanged) {
		t.Fatalf("update of a read version = %v, want ErrProviderChanged", staleErr)
	}

	kept, err := s.GetProviderConfig(ctx, "corp")
	if err != nil || kept.DisplayName != "Corp SSO" {
		t.Fatalf("display name after a refused update = %q, %v; want Corp SSO", kept.DisplayName, err)
	}

	missing := newProviderConfig("none")
	missing.Version = 2

	if err := s.UpdateProviderConfig(ctx, missing, providerEntry("none", at(8)), nil, allowReach); !errors.Is(
		err, session.ErrProviderNotFound,
	) {
		t.Fatalf("update of an unknown provider = %v, want ErrProviderNotFound", err)
	}
}

// testProviderDelete proves that a delete refuses a provider ID that a
// principal, also a deleted one, has in its subject, and that a subject of
// another provider with the same start does not count.
func testProviderDelete(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	mustCreateProvider(t, s, newProviderConfig("corp"))
	mustCreateProvider(t, s, newProviderConfig("co"))
	mustSubjectPrincipal(t, s, "prn-1", "corp:248289761001")

	if err := s.DeleteProviderConfig(ctx, "corp", providerEntry("corp", at(6)), nil); !errors.Is(
		err, session.ErrProviderInUse,
	) {
		t.Fatalf("delete of a provider with a principal = %v, want ErrProviderInUse", err)
	}

	e := entry("ses-x", at(7))
	e.Object = principal.Ref("prn-1")

	if err := s.DeletePrincipal(ctx, "prn-1", e); err != nil {
		t.Fatalf("delete principal: %v", err)
	}

	if err := s.DeleteProviderConfig(ctx, "corp", providerEntry("corp", at(8)), nil); !errors.Is(
		err, session.ErrProviderInUse,
	) {
		t.Fatalf("delete of a provider with a deleted principal = %v, want ErrProviderInUse", err)
	}

	if err := s.DeleteProviderConfig(ctx, "co", providerEntry("co", at(8)), nil); err != nil {
		t.Fatalf("delete of a provider with no principal: %v", err)
	}

	if _, err := s.GetProviderConfig(ctx, "co"); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("get after a delete = %v, want ErrProviderNotFound", err)
	}

	if err := s.DeleteProviderConfig(ctx, "co", providerEntry("co", at(9)), nil); !errors.Is(
		err, session.ErrProviderNotFound,
	) {
		t.Fatalf("second delete = %v, want ErrProviderNotFound", err)
	}
}

// mustSubjectPrincipal creates the person id with subject.
func mustSubjectPrincipal(t *testing.T, s Store, id, subject string) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), DisabledAt: time.Time{}, ID: id, Subject: subject,
		DisplayName: "Name of " + id, Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	e := entry("ses-x", at(0))
	e.Object = principal.Ref(id)

	if err := s.CreatePrincipal(t.Context(), p, e); err != nil {
		t.Fatalf("create principal %q: %v", id, err)
	}
}

// testRefusedProviderCreateBindsNothing proves that a create whose audit entry
// is refused binds no issuer to the ID: the binding is in the transaction of the
// provider and its entry. The corrected create then works.
func testRefusedProviderCreateBindsNothing(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	wrong := newProviderConfig("corp")
	wrong.Issuer = "https://wrong.example"

	bad := providerEntry("corp", at(5))
	bad.Action = ""

	wantErr(
		t,
		"create with a refused entry",
		s.CreateProviderConfig(ctx, wrong, bad, allowReach),
		audit.ErrInvalidEntry,
	)
	mustCreateProvider(t, s, newProviderConfig("corp"))

	if err := s.DeleteProviderConfig(ctx, "corp", providerEntry("corp", at(7)), nil); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// The binding of a deleted provider stays, so its ID keeps its people.
	wantErr(t, "create with the ID of a deleted provider and another issuer",
		s.CreateProviderConfig(ctx, wrong, providerEntry("corp", at(8)), allowReach), session.ErrIssuerChanged)
}

// testProviderWriteKeepsIssuer proves that a create and an update that the bound
// issuer refuses change nothing and append no entry.
func testProviderWriteKeepsIssuer(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	recorded, err := s.BindProvider(ctx, "corp", "https://old.example", at(4))
	if err != nil || recorded != "https://old.example" {
		t.Fatalf("bind = %q, %v", recorded, err)
	}

	wantErr(
		t,
		"create with another issuer",
		s.CreateProviderConfig(
			ctx,
			newProviderConfig("corp"),
			providerEntry("corp", at(5)),
			allowReach,
		),
		session.ErrIssuerChanged,
	)

	_, err = s.GetProviderConfig(ctx, "corp")
	wantErr(t, "provider of the refused create", err, session.ErrProviderNotFound)

	// A create binds its own issuer, in the form that the start of a server
	// compares.
	beta := newProviderConfig("beta")
	beta.Issuer = "https://BETA.example/"
	mustCreateProvider(t, s, beta)

	recorded, err = s.BindProvider(ctx, "beta", "https://other.example", at(6))
	if err != nil || recorded != "https://beta.example" {
		t.Fatalf("issuer of the create = %q, %v; want https://beta.example", recorded, err)
	}

	moved := beta
	moved.Issuer, moved.Version = "https://moved.example", 2
	wantErr(t, "update to another issuer",
		s.UpdateProviderConfig(ctx, moved, providerEntry("beta", at(7)), nil, allowReach), session.ErrIssuerChanged)

	got, err := s.GetProviderConfig(ctx, "beta")
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	equalProviderConfig(t, got, beta)

	entries, ok := s.(auditLister)
	if !ok {
		return
	}

	listing, err := entries.List(ctx, audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	written := slices.DeleteFunc(listing.Entries, func(e audit.Entry) bool {
		return !strings.HasPrefix(e.Object, "sign-in-provider:")
	})
	if len(written) != 1 || written[0].Object != "sign-in-provider:beta" {
		t.Fatalf("entries of providers = %+v, want the one of the create of beta", written)
	}
}

// testProviderChangeAppendsEntry proves that each change appends its
// entry, and that a refused change appends none.
func testProviderChangeAppendsEntry(t *testing.T, s Store) {
	t.Helper()

	entries, ok := s.(auditLister)
	if !ok {
		t.Skip("the store keeps no audit log to read")
	}

	ctx := t.Context()
	corp := newProviderConfig("corp")
	mustCreateProvider(t, s, corp)

	corp.Version, corp.UpdatedAt = 2, at(6)
	if err := s.UpdateProviderConfig(ctx, corp, providerEntry("corp", at(6)), nil, allowReach); err != nil {
		t.Fatalf("update: %v", err)
	}

	if err := s.UpdateProviderConfig(ctx, corp, providerEntry("corp", at(7)), nil, allowReach); !errors.Is(
		err, session.ErrProviderChanged,
	) {
		t.Fatalf("stale update = %v, want ErrProviderChanged", err)
	}

	if err := s.DeleteProviderConfig(ctx, "corp", providerEntry("corp", at(8)), nil); err != nil {
		t.Fatalf("delete: %v", err)
	}

	listing, err := entries.List(ctx, audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	var times []time.Time

	for i := range listing.Entries {
		if listing.Entries[i].Object == "sign-in-provider:corp" {
			times = append(times, listing.Entries[i].At)
		}
	}

	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })

	if want := []time.Time{at(5), at(6), at(8)}; !slices.EqualFunc(times, want, time.Time.Equal) {
		t.Fatalf("provider entries at %v, want the create, the update and the delete: %v", times, want)
	}
}
