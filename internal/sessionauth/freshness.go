package sessionauth

import (
	"net/url"

	"opendustpan.org/opendustpan/pkg/localuser"
)

// The wire values of a refused fresh authentication. Each adapter that
// refuses a write for a missing or old sign-in uses them, so the answers stay
// the same on every API.
const (
	// FreshStepRequiredCode is the errorCode of a write that has no fresh
	// authentication.
	FreshStepRequiredCode = "mfa.fresh-step-required"
	// FreshStepRequiredMessage is the text of a write from a request with no
	// console session, for example one with an access token.
	FreshStepRequiredMessage = "a change needs a console session with a recent sign-in; " +
		"sign in to the console again"
	// SignInStartPrefix starts the path of the start of a sign-in, before the
	// provider.
	SignInStartPrefix = "/api/server/sign-in/"
	// LocalSignInPath is the route of the password sign-in of a local
	// user. It takes a POST and is no page to open.
	LocalSignInPath = "/api/dustpan/v1/sign-in/password"
	// FactorSignInPath is the route that starts a sign-in with a factor of the
	// person, a passkey. It takes a POST and is no page to open.
	FactorSignInPath = "/api/dustpan/v1/sign-in/passkey/begin"
)

// FreshSignInPath returns the path of a new sign-in for a session of the
// provider: the start path with ?fresh=1 for an identity provider, and the
// password route for a local user, who has no start route. Each refusal of an
// old sign-in names it in the field reauthenticate. A route that accepts only
// a factor names FactorSignInPath.
func FreshSignInPath(provider string) string {
	if provider == localuser.ProviderID {
		return LocalSignInPath
	}

	return SignInStartPrefix + url.PathEscape(provider) + "?fresh=1"
}
