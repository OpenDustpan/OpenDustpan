package errcode

// Codes of a sign-in.
const (
	// SignInOtherSite means that the sign-in request comes from another site: its
	// Origin is not an allowed origin of the console, or the browser marked it as
	// cross-site. It tells nothing about the person.
	SignInOtherSite = "sign-in.other-site"
	// SignInFailed means that the user name or the password is wrong, or that the
	// person cannot sign in now. The answer tells nothing more, so it does not
	// tell that a user exists.
	SignInFailed = "sign-in.failed"
	// SignInUnavailable means that the server cannot use the sign-in provider now, for
	// example because its directory does not answer.
	SignInUnavailable = "sign-in.unavailable"
	// SignInProviderBusy means that too many sign-ins wait for the identity
	// provider on this server.
	SignInProviderBusy = "sign-in.provider-busy"
	// SignInProvidersUnavailable means that the server has not read the sign-in
	// providers yet, so it does not know which headers it must remove.
	SignInProvidersUnavailable = "sign-in.providers-unavailable"
	// SignInSubjectMissing means that the identity provider sent no usable sub
	// claim. It is the reason of the audit entry. The browser gets the generic
	// answer of a failed sign-in.
	SignInSubjectMissing = "sign-in.subject-missing"
	// SignInUntrustedProxy means that a sign-in with the trusted header of a
	// proxy came from an address that is not in the proxy list of the provider.
	SignInUntrustedProxy = "sign-in.untrusted-proxy"
	// SignInFreshUnsupported means that the sign-in asked for a new
	// authentication, and that the sign-in provider cannot prove one.
	SignInFreshUnsupported = "sign-in.fresh-unsupported"
)

// signInSpecs are the codes of the sign-in.
func signInSpecs() []Spec {
	return []Spec{
		{
			Code:    SignInRefused,
			Meaning: "the server refuses the sign-in for a reason that is not a missing permission",
			Args:    nil,
		},
		{
			Code:    SignInFailed,
			Meaning: "the user name or the password is wrong, or the person cannot sign in now",
			Args:    nil,
		},
		{
			Code:    SignInOtherSite,
			Meaning: "the sign-in request comes from another site: open the server at its public URL",
			Args:    nil,
		},
		{
			Code:    SignInUnavailable,
			Meaning: "the sign-in provider is not available now",
			Args:    nil,
		},
		{
			Code:    SignInProviderBusy,
			Meaning: "too many sign-ins wait for the identity provider on this server",
			Args:    nil,
		},
		{
			Code:    SignInProvidersUnavailable,
			Meaning: "the server cannot read the sign-in providers, so it serves no request",
			Args:    nil,
		},
		{
			Code:    SignInSubjectMissing,
			Meaning: "the identity provider sent no usable sub claim, so the server cannot identify the person",
			Args:    nil,
		},
		{
			Code:    SignInUntrustedProxy,
			Meaning: "the request did not come from an address in the proxy list of the sign-in provider",
			Args:    nil,
		},
		{
			Code:    SignInFreshUnsupported,
			Meaning: "the sign-in provider cannot prove a new authentication",
			Args:    nil,
		},
	}
}
