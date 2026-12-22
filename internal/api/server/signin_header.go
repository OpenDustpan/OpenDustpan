package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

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

// headerSignIn signs a person in with the signed token that the proxy of
// provider put into the request r. It makes no request to an identity provider
// and needs no callback: the proxy did both. The method checks the address of
// the connection, the signature and the claims at each sign-in. The sign-in
// service writes the audit entry of each refusal, with that address.
func (h *Handler) headerSignIn(
	w http.ResponseWriter, r *http.Request, provider *SignInProvider, fresh bool, returnPath string,
) {
	ctx := r.Context()

	noStore(w)

	if fresh {
		// The proxy sends no proof of a new authentication. The server says so
		// and does not sign the person in without it.
		h.writeError(ctx, w, errHeaderFresh)

		return
	}

	facts := headerFacts(r, provider, h.signIn.sessions.Now())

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

// headerFacts returns the part of r that the method of provider can read: the
// address of the connection and the headers that the method names. It passes no
// other header, no cookie and no forwarded address.
func headerFacts(r *http.Request, provider *SignInProvider, now time.Time) session.RequestFacts {
	names := provider.Header.Headers()
	headers := make(map[string][]string, len(names))

	for _, name := range names {
		if values := r.Header.Values(name); len(values) > 0 {
			headers[name] = slices.Clone(values)
		}
	}

	peer := headerauth.PeerOf(r)

	return session.RequestFacts{
		ReceivedAt: now, Headers: headers, ProviderID: provider.ID, ClientChain: nil, Peer: peer, Client: peer,
	}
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

// startProvider returns the provider of the start or the callback r. An unknown
// or disabled provider gives errUnknownProvider.
func (h *Handler) startProvider(ctx context.Context, r *http.Request) (SignInProvider, error) {
	provider, ok, err := h.signIn.provider(ctx, r.PathValue("provider"))
	if err != nil || !ok {
		return provider, cmp.Or(err, errUnknownProvider)
	}

	return provider, nil
}
