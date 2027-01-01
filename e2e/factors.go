//go:build e2e

package e2e

import "net/http"

// firstFactorCoveringTest drives the routes that give a person the first
// second factor: no CLI enrolls a factor.
const firstFactorCoveringTest = "TestFirstFactorWithCode"

// factorAllowEntries returns the routes of the enrollment of a second factor.
func factorAllowEntries() []AllowEntry {
	const reason = "Console route: no CLI enrolls a second factor. The harness plays the browser of the person and " +
		"of an administrator with a cookie jar, and checks each answer."

	routes := []struct{ method, path string }{
		{http.MethodPost, "/api/dustpan/v1/principals/{principal}/enrollment-codes"},
		{http.MethodGet, "/api/dustpan/v1/principals/{principal}/enrollment-codes"},
		{http.MethodDelete, "/api/dustpan/v1/principals/{principal}/enrollment-codes/{code}"},
		{http.MethodPost, "/api/dustpan/v1/me/factors/totp/enroll"},
		{http.MethodPost, "/api/dustpan/v1/me/factors/totp/{id}/confirm"},
		{http.MethodGet, "/api/dustpan/v1/me/factors"},
		{http.MethodDelete, "/api/dustpan/v1/me/factors/totp/{id}"},
	}

	out := make([]AllowEntry, 0, len(routes))
	for _, r := range routes {
		out = append(out, AllowEntry{
			Method: r.method, Path: r.path, CoveringTest: firstFactorCoveringTest, Reason: reason,
		})
	}

	return out
}
