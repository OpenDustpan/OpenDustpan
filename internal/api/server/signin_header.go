package server

import (
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/headerauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// Errors of a sign-in with the trusted header of a proxy.
var (
	errUntrustedProxy = errors.New("sign-in refused: the request did not come through the proxy of the sign-in " +
		"provider; open the console through the proxy")
	errHeaderFresh = errors.New("this sign-in provider cannot prove a new authentication; leave out the query " +
		"parameter fresh")
)

// Kind returns the kind of the sign-in method of p, or an empty kind for a
// provider with no method. An empty kind signs nobody in.
func (p *SignInProvider) Kind() session.MethodKind {
	switch {
	case p.Method != nil:
		return p.Method.Kind()
	case p.Header != nil:
		return p.Header.Kind()
	default:
		return ""
	}
}

// classifyHeaderSignIn maps the errors of a sign-in with a trusted header.
func classifyHeaderSignIn(err error) (failure, bool) {
	switch {
	case errors.Is(err, errUntrustedProxy):
		return failCoded(http.StatusUnauthorized, errUntrustedProxy.Error(), errcode.SignInUntrustedProxy), true
	case errors.Is(err, errHeaderFresh):
		return failCoded(http.StatusBadRequest, errHeaderFresh.Error(), errcode.SignInFreshUnsupported), true
	default:
		return fail(0, ""), false
	}
}

// headerSignIn signs a person in with the signed token that the proxy of
// provider put into the request r. It makes no request to an identity provider
// and needs no callback: the proxy did both. The method checks the address of
// the connection, the signature and the claims at each sign-in. The sign-in
// service writes the audit entry of each refusal, with that address.
func (h *Handler) headerSignIn(w http.ResponseWriter, r *http.Request, provider *SignInProvider, returnPath string) {
	ctx := r.Context()

	noStore(w)

	facts := headerauth.FactsOf(r, provider.Header.Headers(), provider.ID, h.signIn.sessions.Now())

	var (
		assertion session.Assertion
		methodErr error
	)

	if takeStripped(r, provider.ID) {
		// The method would only see a request with no token. The refusal must
		// name the real cause: the server removed the header.
		methodErr = fmt.Errorf("%w: the server removed the header", session.ErrUntrustedSource)
	} else {
		assertion, methodErr = provider.Header.FromRequest(ctx, facts)
	}

	h.completeSignIn(w, r, provider, &signInOutcome{
		err: methodErr, assertion: assertion, peer: facts.Peer, returnPath: returnPath,
	})
}

// signInError returns the answer for the error err of a refused sign-in whose
// reason is not about the principal. Only a request that did not come through
// the proxy gets its own answer, because it tells how to connect and nothing
// about a person.
func signInError(reason string) error {
	if reason == errcode.SignInUntrustedProxy {
		return errUntrustedProxy
	}

	return errSignInFailed
}
