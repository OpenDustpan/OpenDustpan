package server

import "testing"

// TestSignInRouteKeysNeverClash gives a provider the ID of each fixed route.
// The key of the limiter still differs, so a refusal of the provider never
// hides a refusal of the fixed route.
func TestSignInRouteKeysNeverClash(t *testing.T) {
	t.Parallel()

	fixed := []signInRoute{passkeySignInRoute(), passwordSignInRoute(), devCodeSignInRoute(), otherSignInRoute()}
	seen := map[string]bool{}

	for _, route := range fixed {
		for _, r := range []signInRoute{
			route, providerSignInRoute(string(route.kind)), providerSignInRoute(string(route.kind) + ":"),
			providerSignInRoute(route.limiterCode()),
		} {
			if code := r.limiterCode(); seen[code] {
				t.Errorf("code %q of %+v is used two times", code, r)
			} else {
				seen[code] = true
			}
		}
	}
}
