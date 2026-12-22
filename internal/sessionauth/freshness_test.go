package sessionauth_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/sessionauth"
)

func TestFreshSignInPath(t *testing.T) {
	t.Parallel()

	for provider, want := range map[string]string{
		"corp": "/api/server/sign-in/corp?fresh=1",
		// A local user has no start route.
		"local": "/api/dustpan/v1/sign-in/password",
		// A provider ID cannot change the path or the query.
		"../x?fresh=0#a": "/api/server/sign-in/..%2Fx%3Ffresh=0%23a?fresh=1",
	} {
		if got := sessionauth.FreshSignInPath(provider); got != want {
			t.Errorf("FreshSignInPath(%q) = %q, want %q", provider, got, want)
		}
	}
}
