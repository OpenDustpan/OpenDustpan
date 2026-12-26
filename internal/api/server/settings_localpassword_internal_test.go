package server

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
)

// handlerWith returns a handler whose sign-in state is set by fill. A nil
// fill gives a handler with no sign-in state.
func handlerWith(fill func(*signInState)) *Handler {
	h := new(Handler)

	if fill != nil {
		state := new(signInState)
		fill(state)
		h.signIn = state
	}

	return h
}

// TestHasIdentityProvider sends each shape of the sign-in state straight to
// hasIdentityProvider, as if every other layer failed. A handler with no
// sign-in state, and one with no provider of any kind, has none.
func TestHasIdentityProvider(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		h    *Handler
		want bool
	}{
		{"no sign-in state", handlerWith(nil), false},
		{"empty sign-in state", handlerWith(func(*signInState) {}), false},
		{"a provider of the configuration", handlerWith(func(s *signInState) {
			var p SignInProvider

			s.providers = map[string]SignInProvider{"corp": p}
		}), true},
		{"a password provider of the configuration", handlerWith(func(s *signInState) {
			var p PasswordProvider

			s.passwordProviders = map[string]PasswordProvider{"ldap": p}
		}), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := tt.h.hasIdentityProvider(t.Context())
			if err != nil || got != tt.want {
				t.Fatalf("hasIdentityProvider = %v, %v; want %v, nil", got, err, tt.want)
			}
		})
	}
}

// TestRemovesLastProvider sends each shape of the stored providers straight
// to removesLastProvider, as if every other layer failed. Only a change of
// the one enabled provider removes the last provider.
func TestRemovesLastProvider(t *testing.T) {
	t.Parallel()

	on := func(id string) session.ProviderConfig {
		var p session.ProviderConfig

		p.ID, p.Enabled, p.Version, p.Mode, p.DisplayName = id, true, 1, session.ModeOIDC, id
		p.Issuer, p.ClientID, p.SealedSecret = "https://idp.example", "dustpan", []byte("sealed")
		p.CreatedAt, p.UpdatedAt = time.Unix(1, 0), time.Unix(1, 0)

		return p
	}
	off := func(id string) session.ProviderConfig {
		p := on(id)
		p.Enabled = false

		return p
	}

	damaged := func(id string) session.ProviderConfig {
		p := on(id)
		p.ClientID = ""

		return p
	}

	tests := []struct {
		name   string
		stored []session.ProviderConfig
		id     string
		want   bool
	}{
		{"no provider", nil, "beta", false},
		{"the one enabled provider", []session.ProviderConfig{on("beta")}, "beta", true},
		{
			"the one enabled provider next to a disabled one",
			[]session.ProviderConfig{on("beta"), off("gamma")},
			"beta", true,
		},
		{
			"the one sound provider next to a damaged one",
			[]session.ProviderConfig{on("beta"), damaged("gamma")},
			"beta", true,
		},
		{"another enabled provider stays", []session.ProviderConfig{on("beta"), on("gamma")}, "beta", false},
		{"a disabled provider", []session.ProviderConfig{off("beta")}, "beta", false},
		{"an unknown provider", []session.ProviderConfig{on("beta")}, "gamma", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := removesLastProvider(tt.stored, tt.id); got != tt.want {
				t.Fatalf("removesLastProvider = %v, want %v", got, tt.want)
			}
		})
	}
}

// errOtherStoreError is an error of a store that is not a refusal of the
// rule.
var errOtherStoreError = errors.New("other")

// TestProviderLockoutError proves that each refusal of the rule of a sign-in
// path in the transaction of a provider write gets the answer of the rule,
// and that any other error stays as it is.
func TestProviderLockoutError(t *testing.T) {
	t.Parallel()

	other := errOtherStoreError

	tests := []struct {
		in, want error
	}{
		{in: fmt.Errorf("delete: %w", localuser.ErrNoSignInPath), want: errProviderNoSignInPath},
		{in: fmt.Errorf("disable: %w", localuser.ErrSignInPathUnavailable), want: errSignInPathUnknown},
		{in: other, want: other},
	}

	for _, tc := range tests {
		if got := providerLockoutError(tc.in); !errors.Is(got, tc.want) {
			t.Fatalf("providerLockoutError(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestSettingsErrorOfTheSignInPath proves that each refusal of the guard of a
// settings change gets the answer of the rule.
func TestSettingsErrorOfTheSignInPath(t *testing.T) {
	t.Parallel()

	got := settingsChangeError(fmt.Errorf("change: %w", localuser.ErrNoSignInPath))
	if !errors.Is(got, errNoSignInPath) {
		t.Fatalf("settingsError of ErrNoSignInPath = %v, want errNoSignInPath", got)
	}

	got = settingsChangeError(fmt.Errorf("change: %w", localuser.ErrSignInPathUnavailable))
	if !errors.Is(got, errSignInPathUnknown) {
		t.Fatalf("settingsError of ErrSignInPathUnavailable = %v, want errSignInPathUnknown", got)
	}
}
