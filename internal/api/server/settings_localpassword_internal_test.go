package server

import (
	"testing"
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
