package dustpan

import (
	"testing"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/consolesignin"
)

// TestConsoleSignInOfFailsClosed sends each pair of a sign-in and a condition
// to the condition that the local-user service gets. A pair that does not
// match gives the cause of a missing public URL, so the password sign-in
// stays off.
func TestConsoleSignInOfFailsClosed(t *testing.T) {
	t.Parallel()

	in := new(serverapi.SignIn)

	cases := []struct {
		name   string
		signIn *serverapi.SignIn
		c      consolesignin.Condition
		want   consolesignin.Condition
	}{
		{"sign-in from the store", in, consolesignin.Stored, consolesignin.Stored},
		{"sign-in from a provider", in, consolesignin.Provider, consolesignin.Provider},
		{"no sign-in with a cause", nil, consolesignin.NoSessions, consolesignin.NoSessions},
		{"sign-in with a cause of none", in, consolesignin.NoSessions, consolesignin.NoPublicURL},
		{"sign-in with no condition", in, "", consolesignin.NoPublicURL},
		{"no sign-in that claims the store", nil, consolesignin.Stored, consolesignin.NoPublicURL},
		{"no sign-in with no condition", nil, "", consolesignin.NoPublicURL},
		{"no sign-in with an unknown condition", nil, "unknown", consolesignin.NoPublicURL},
	}

	for _, tc := range cases {
		cfg := new(settings)
		cfg.consoleSignIn = tc.c

		if got := consoleSignInOf(cfg, tc.signIn); got != tc.want {
			t.Errorf("%s: consoleSignInOf = %q, want %q", tc.name, got, tc.want)
		}
	}
}
