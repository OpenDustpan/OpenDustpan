package server

import (
	"testing"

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

		p.ID, p.Enabled = id, true

		return p
	}
	off := func(id string) session.ProviderConfig {
		p := on(id)
		p.Enabled = false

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
