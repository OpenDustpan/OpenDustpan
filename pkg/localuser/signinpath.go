package localuser

import "errors"

// ErrNoSignInPath reports a state, or a change, that leaves the password
// sign-in at "false" while the installation has no identity provider. Nobody
// could then sign in to the console, and an access token cannot give the
// fresh step that a change back needs. It also reports a change that takes the
// last sound identity provider while an enabled damaged one stays, for each value
// of the setting: beside that provider, the password sign-in is off.
var ErrNoSignInPath = errors.New(
	"the password sign-in is off and the installation has no identity provider, so nobody could sign in",
)

// ErrSignInPathUnavailable reports that the server cannot read what the rule
// of a sign-in path needs. The rule fails closed on it: the change does not
// run.
var ErrSignInPathUnavailable = errors.New("the server cannot check that a sign-in path remains")
