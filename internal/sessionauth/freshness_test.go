package sessionauth_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/sessionauth"
)

func TestFreshSignInPath(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		provider string
		want     string
		method   sessionauth.StepMethod
	}{
		{"OIDC", "corp", "/api/server/sign-in/corp?fresh=1", sessionauth.StepMethodSSO},
		{"plain OAuth 2.0", "git", "/api/server/sign-in/git?fresh=1", sessionauth.StepMethodOwnFactor},
		{"local user", "local", "/api/dustpan/v1/sign-in/password", sessionauth.StepMethodLocal},
		{
			"directory", "ldap", "/api/dustpan/v1/sign-in/providers/ldap/password",
			sessionauth.StepMethodDirectory,
		},
		{"deleted provider", "gone", "", sessionauth.StepMethodUnknown},
		{"method of another version", "corp", "", sessionauth.StepMethod(99)},
		// A provider ID cannot change the path or the query.
		{
			"hostile start", "../x?fresh=0#a", "/api/server/sign-in/..%2Fx%3Ffresh=0%23a?fresh=1",
			sessionauth.StepMethodSSO,
		},
		{
			"hostile directory", "../x?a", "/api/dustpan/v1/sign-in/providers/..%2Fx%3Fa/password",
			sessionauth.StepMethodDirectory,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := sessionauth.FreshSignInPath(tc.provider, tc.method); got != tc.want {
				t.Errorf("FreshSignInPath(%q) = %q, want %q", tc.provider, got, tc.want)
			}
		})
	}
}
