package session_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestProviderAdminStoredRowWithARefusedIssuer starts from a stored row, in
// use, whose issuer the current rule refuses: a row of an older version or of
// a restored backup. An administrator can always disable it. The refusal of a
// change of the issuer and of a delete stays, and neither text holds the
// issuer.
func TestProviderAdminStoredRowWithARefusedIssuer(t *testing.T) {
	t.Parallel()

	for name, issuer := range map[string]string{
		"trailing dot":      "https://idp.example.",
		"dot-dot segment":   "https://idp.example/a/../b",
		"encoded dot-dot":   "https://idp.example/%2e%2e/b",
		"upper-case scheme": "HTTPS://idp.example",
		"pipe in the path":  "https://idp.example/a|b",
		"user information":  fakecred.URL("https", "user", "s3cr3t", "idp.example", ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newAdminFixture(t)
			stored := seedRefusedRow(t, f, issuer)

			requireSignInRefused(t, issuer)
			requireIssuerChangeRefused(t, f, stored)

			err := f.admin.Delete(t.Context(), sessionCallerEntry(), stored.ID)
			if !errors.Is(err, session.ErrProviderInUse) {
				t.Fatalf("delete = %v, want ErrProviderInUse", err)
			}

			requireDisableWorks(t, f, stored)
		})
	}
}

// seedRefusedRow stores a provider that is in use, and whose issuer is the
// refused issuer, next to a valid provider "other".
func seedRefusedRow(t *testing.T, f adminFixture, issuer string) session.ProviderConfig {
	t.Helper()

	stored, err := f.admin.Create(t.Context(), sessionCallerEntry(), corpInput(), allowReach)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	stored.Issuer = issuer
	f.store.providers[stored.ID] = stored
	f.store.inUse = []string{stored.ID}
	f.binder.issuers[stored.ID] = issuer

	other := stored
	other.ID, other.Issuer = "other", "https://idp.example/other"
	f.store.providers[other.ID] = other

	return stored
}

// requireSignInRefused checks that the sign-in client refuses the issuer
// with no part of it in the text, and that a valid issuer still makes a client.
func requireSignInRefused(t *testing.T, issuer string) {
	t.Helper()

	cfg := oauth.Config{
		TLS:        tlspolicy.Policy{},
		HTTPClient: nil, Now: nil, Issuer: issuer, ClientID: "dustpan", ClientSecret: "x",
		RedirectURL: "https://dustpan.example/cb", Scopes: nil,
	}

	_, err := oauth.NewLazy(cfg)
	if !errors.Is(err, oauth.ErrConfig) {
		t.Fatalf("NewLazy on the refused issuer = %v, want ErrConfig", err)
	}

	if strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("the error holds the user information: %v", err)
	}

	cfg.Issuer = "https://idp.example/other"
	if _, err := oauth.NewLazy(cfg); err != nil {
		t.Fatalf("NewLazy on the other provider: %v", err)
	}
}

// requireIssuerChangeRefused checks that a change of the issuer is refused
// with a text that holds no stored issuer and does not tell to restore it.
func requireIssuerChangeRefused(t *testing.T, f adminFixture, stored session.ProviderConfig) {
	t.Helper()

	fixed := "https://idp.example/fixed"

	_, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), stored.ID, session.ProviderChange{
		Mode:                nil,
		Issuer:              &fixed,
		DisplayName:         nil,
		ClientID:            nil,
		ClientSecret:        nil,
		Scopes:              nil,
		OAuth:               noOAuthChange(),
		CASServerURL:        nil,
		CASSubjectAttribute: nil,
		HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
		HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
		AutoCreate: nil,
		Enabled:    nil,
		Version:    stored.Version,
	}, allowReach)
	if !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("change of the issuer = %v, want ErrIssuerChanged", err)
	}

	if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "configuration") {
		t.Errorf("the text holds the stored issuer or tells to restore it: %v", err)
	}
}

// requireDisableWorks checks that the disable works, takes the narrowing
// write and leaves the other provider as it was.
func requireDisableWorks(t *testing.T, f adminFixture, stored session.ProviderConfig) {
	t.Helper()

	off := false

	got, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), stored.ID, session.ProviderChange{
		Mode:                nil,
		Issuer:              nil,
		DisplayName:         nil,
		ClientID:            nil,
		ClientSecret:        nil,
		Scopes:              nil,
		OAuth:               noOAuthChange(),
		CASServerURL:        nil,
		CASSubjectAttribute: nil,
		HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
		HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
		AutoCreate: nil,
		Enabled:    &off,
		Version:    stored.Version,
	}, allowReach)
	if err != nil {
		t.Fatalf("disable: %v", err)
	}

	if got.Enabled || f.store.disables != 1 {
		t.Errorf("enabled %v, narrowing writes %d, want false and 1", got.Enabled, f.store.disables)
	}

	if !f.store.providers["other"].Enabled {
		t.Error("the other provider changed")
	}
}

// TestProviderAdminRefusedRowHostileChanges sends each change that is not a
// plain disable to a stored row with a refused issuer. Each is refused with no
// write, no audit entry and no change of the row, and no text holds the issuer.
func TestProviderAdminRefusedRowHostileChanges(t *testing.T) {
	t.Parallel()

	const refused = "https://idp.example."

	fixed, value, name, off, on := "https://idp.example/fixed", "x", "x", false, true
	noScopes := []string{}

	for _, tc := range []struct {
		change  func(c *session.ProviderChange)
		wantErr error
		name    string
	}{
		{func(c *session.ProviderChange) { c.Enabled, c.Issuer = &off, &fixed }, session.ErrIssuerChanged, "disable and a new issuer"},
		{func(c *session.ProviderChange) { c.Enabled, c.ClientSecret = &off, &value }, session.ErrInvalidProvider, "disable and a client secret"},
		{func(c *session.ProviderChange) { c.Enabled, c.DisplayName = &off, &name }, session.ErrInvalidProvider, "disable and a display name"},
		{func(c *session.ProviderChange) { c.Enabled, c.Scopes = &off, &noScopes }, session.ErrInvalidProvider, "disable and empty scopes"},
		{func(c *session.ProviderChange) { c.Enabled = &on }, session.ErrInvalidProvider, "enable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newAdminFixture(t)
			stored := seedRefusedRow(t, f, refused)
			before, entries := f.store.providers[stored.ID], len(f.store.entries)

			c := session.ProviderChange{
				Mode:                nil,
				Issuer:              nil,
				DisplayName:         nil,
				ClientID:            nil,
				ClientSecret:        nil,
				Scopes:              nil,
				OAuth:               noOAuthChange(),
				CASServerURL:        nil,
				CASSubjectAttribute: nil,
				HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
				HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
				AutoCreate: nil,
				Enabled:    nil,
				Version:    stored.Version,
			}
			tc.change(&c)

			_, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), stored.ID, c, allowReach)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("update = %v, want %v", err, tc.wantErr)
			}

			if strings.Contains(err.Error(), "idp.example.") {
				t.Errorf("the error holds the issuer: %v", err)
			}

			if f.store.disables != 0 || len(f.store.entries) != entries ||
				!reflect.DeepEqual(f.store.providers[stored.ID], before) {
				t.Errorf("a refused change wrote: narrowing writes %d, entries %d, row %+v",
					f.store.disables, len(f.store.entries)-entries, f.store.providers[stored.ID])
			}
		})
	}
}

// TestProviderAdminRefusedRowDisableSequence disables a refused row with its
// own issuer value, disables it again with no write, and refuses to enable it.
func TestProviderAdminRefusedRowDisableSequence(t *testing.T) {
	t.Parallel()

	const refused = "https://idp.example."

	f := newAdminFixture(t)
	stored := seedRefusedRow(t, f, refused)
	off, on, same := false, true, refused

	change := func(version int64, enabled *bool, issuer *string) session.ProviderChange {
		return session.ProviderChange{
			Mode:                nil,
			Issuer:              issuer,
			DisplayName:         nil,
			ClientID:            nil,
			ClientSecret:        nil,
			Scopes:              nil,
			OAuth:               noOAuthChange(),
			CASServerURL:        nil,
			CASSubjectAttribute: nil,
			HeaderPreset:        nil, HeaderName: nil, HeaderIssuer: nil, HeaderAudience: nil,
			HeaderKeyURL: nil, HeaderSignerARN: nil, HeaderClientID: nil, HeaderTrustedProxies: nil,
			AutoCreate: nil,
			Enabled:    enabled,
			Version:    version,
		}
	}

	got, _, err := f.admin.Update(
		t.Context(),
		sessionCallerEntry(),
		stored.ID,
		change(stored.Version, &off, &same),
		allowReach,
	)
	if err != nil || got.Enabled || f.store.disables != 1 {
		t.Fatalf("disable with the same issuer = %v, enabled %v, narrowing writes %d, want ok, false, 1",
			err, got.Enabled, f.store.disables)
	}

	entries, row := len(f.store.entries), f.store.providers[stored.ID]

	again, _, err := f.admin.Update(
		t.Context(),
		sessionCallerEntry(),
		stored.ID,
		change(got.Version, &off, nil),
		allowReach,
	)
	if err != nil || again.Enabled || again.Version != got.Version {
		t.Fatalf("disable of a disabled row = %v, enabled %v, version %d, want ok, false, %d",
			err, again.Enabled, again.Version, got.Version)
	}

	if f.store.disables != 1 || len(f.store.entries) != entries ||
		!reflect.DeepEqual(f.store.providers[stored.ID], row) {
		t.Errorf("a disable of a disabled row wrote: narrowing writes %d, entries %d",
			f.store.disables, len(f.store.entries)-entries)
	}

	_, _, err = f.admin.Update(t.Context(), sessionCallerEntry(), stored.ID, change(got.Version, &on, nil), allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("enable after the disable = %v, want ErrInvalidProvider", err)
	}

	if !reflect.DeepEqual(f.store.providers[stored.ID], row) {
		t.Error("the refused enable changed the row")
	}
}
