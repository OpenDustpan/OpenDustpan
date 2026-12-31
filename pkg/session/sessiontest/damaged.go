package sessiontest

import (
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
)

// RunDamagedProviders proves that a stored list that the store cannot decode
// turns off its own provider only: the reads name the list, the other provider
// stays as it was, and an administrator can disable, repair and delete the
// damaged one. The function damage writes text to the column of the stored
// provider id, behind the port. The function count reads, as the lockout rule of
// a transaction does, how many stored providers can sign a person in.
func RunDamagedProviders(
	t *testing.T,
	s session.ProviderConfigStore,
	damage func(t *testing.T, id, column, text string),
	count func(t *testing.T) int64,
) {
	t.Helper()

	iap := newProviderConfig("iap")
	iap.Mode, iap.Issuer, iap.ClientID = session.ModeHeader, "", ""
	iap.SealedSecret, iap.Scopes = nil, []string{}
	iap.HeaderPreset, iap.HeaderName, iap.HeaderAudience = session.HeaderPresetCustom, "X-Auth-Token", "dustpan"
	iap.HeaderIssuer, iap.HeaderKeyURL = "proxy.example", "https://proxy.example/jwks.json"
	iap.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}

	sound := newProviderConfig("sound")

	for _, p := range []*session.ProviderConfig{&iap, &sound} {
		if err := s.CreateProviderConfig(t.Context(), *p, providerEntry(p.ID, at(5)), allowReach); err != nil {
			t.Fatalf("create %s: %v", p.ID, err)
		}
	}

	for _, text := range []string{``, `{`, `["10.0.0.5/32","proxy.example"]`, `[1]`, `{"a":1}`, `null`} {
		damage(t, "iap", "header_trusted_proxies", text)
		checkDamaged(t, s, session.SettingTrustedProxies, sound)
		checkSignInPaths(t, count, 1)
	}

	// The store can decode these lists, and the rules refuse them.
	for _, text := range []string{`[]`, `["0.0.0.0/0"]`} {
		damage(t, "iap", "header_trusted_proxies", text)
		checkSignInPaths(t, count, 1)
	}

	damage(t, "iap", "header_trusted_proxies", `{`)

	damage(t, "iap", "scopes", `[`)
	checkDamaged(t, s, session.SettingScopes+" "+session.SettingTrustedProxies, sound)

	off := iap
	off.Version, off.UpdatedAt, off.Enabled = 2, at(6), false

	if _, err := s.DisableProviderConfig(t.Context(), off, providerEntry("iap", at(6)), nil); err != nil {
		t.Fatalf("disable the damaged provider: %v", err)
	}

	iap.Version, iap.UpdatedAt = 3, at(7)
	if err := s.UpdateProviderConfig(t.Context(), iap, providerEntry("iap", at(7)), nil, allowReach); err != nil {
		t.Fatalf("repair the damaged provider: %v", err)
	}

	got, err := s.GetProviderConfig(t.Context(), "iap")
	if err != nil || !got.CanSignIn() || got.Validate() != nil {
		t.Fatalf("after the repair = %+v, %v; want a provider that can sign in", got, err)
	}

	checkSignInPaths(t, count, 2)

	damage(t, "iap", "header_trusted_proxies", `{`)

	if err = s.DeleteProviderConfig(t.Context(), "iap", providerEntry("iap", at(8)), nil); err != nil {
		t.Fatalf("delete the damaged provider: %v", err)
	}
}

// checkDamaged fails unless the reads of iap name the unreadable lists in want,
// the provider can sign nobody in, and sound is unchanged in the list.
func checkDamaged(t *testing.T, s session.ProviderConfigStore, want string, sound session.ProviderConfig) {
	t.Helper()

	got, err := s.GetProviderConfig(t.Context(), "iap")
	if err != nil {
		t.Fatalf("get the damaged provider: %v", err)
	}

	list, err := s.ListProviderConfigs(t.Context())
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d providers, %v; want 2", len(list), err)
	}

	for _, p := range []*session.ProviderConfig{&got, &list[0]} {
		if joined := strings.Join(p.Unreadable, " "); joined != want || p.CanSignIn() || p.Validate() == nil {
			t.Fatalf("damaged provider: unreadable %q, can sign in %t; want %q and false", joined, p.CanSignIn(), want)
		}

		if len(p.HeaderTrustedProxies) != 0 {
			t.Fatalf("a damaged list gives the proxies %v, want none", p.HeaderTrustedProxies)
		}
	}

	equalProviderConfig(t, list[1], sound)
}

// checkSignInPaths fails unless count gives want.
func checkSignInPaths(t *testing.T, count func(t *testing.T) int64, want int64) {
	t.Helper()

	if n := count(t); n != want {
		t.Fatalf("%d stored providers can sign a person in, want %d", n, want)
	}
}
