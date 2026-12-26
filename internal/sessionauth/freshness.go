package sessionauth

import (
	"context"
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

// directorySignInPrefix and directorySignInSuffix are the path of the password
// sign-in at a directory, around the provider. It takes a POST.
const (
	directorySignInPrefix = "/api/dustpan/v1/sign-in/providers/"
	directorySignInSuffix = "/password"
)

// FreshSignInPath returns the path of a new sign-in for a session of the
// provider, whose sign-in method is in the group method: the start path with
// ?fresh=1 for a provider with a redirect, and the password route for a local
// user or a directory. It returns "" for an unknown method, for example the one
// of a deleted provider, because no sign-in at it works. Each refusal of an old
// sign-in names it in the field reauthenticate. A route that does not accept
// each sign-in names SignIn.StepPath or FactorSignInPath.
func FreshSignInPath(provider string, method StepMethod) string {
	if method == StepMethodLocal {
		return LocalSignInPath
	}

	if method == StepMethodDirectory {
		return directorySignInPrefix + url.PathEscape(provider) + directorySignInSuffix
	}

	if method == StepMethodSSO || method == StepMethodOwnFactor {
		return SignInStartPrefix + url.PathEscape(provider) + "?fresh=1"
	}

	return ""
}

// StepMethods returns the group of the sign-in method of the provider id. An
// unknown provider gives StepMethodUnknown.
type StepMethods func(ctx context.Context, id string) (StepMethod, error)

// WithStepMethods makes the Checker find the sign-in method of a session with f.
// Without it, the Checker takes each provider other than the local one for an
// identity provider with a start route.
func WithStepMethods(f StepMethods) Option {
	return func(c *Checker) { c.methods = f }
}

// stepMethod returns the group of the sign-in method of the provider. A lookup
// that fails gives StepMethodUnknown: a refusal then names no path that may not
// work.
func (c *Checker) stepMethod(ctx context.Context, provider string) StepMethod {
	if provider == localuser.ProviderID {
		return StepMethodLocal
	}

	if c == nil || c.methods == nil {
		return StepMethodSSO
	}

	method, err := c.methods(ctx, provider)
	if err != nil {
		return StepMethodUnknown
	}

	return method
}

// FreshPath returns the path of a new sign-in that makes the time of the
// sign-in recent, or "" when none is known.
func (s SignIn) FreshPath(ctx context.Context) string {
	return FreshSignInPath(s.Provider, s.checker.stepMethod(ctx, s.Provider))
}

// StepPath returns the path of a sign-in that gives a fresh step on a route that
// accepts an SSO step or a factor, and no password: the identity provider of the
// session when it gives the step, and the sign-in with a passkey otherwise.
func (s SignIn) StepPath(ctx context.Context) string {
	if s.checker.stepMethod(ctx, s.Provider) == StepMethodSSO {
		return FreshSignInPath(s.Provider, StepMethodSSO)
	}

	return FactorSignInPath
}
