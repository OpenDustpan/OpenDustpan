package oauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Client authentication methods of a token endpoint, as OpenID Connect names
// them.
const (
	authMethodBasic = "client_secret_basic"
	authMethodPost  = "client_secret_post"
)

// authMethodsField is the field of a discovery document that names the methods.
const authMethodsField = "token_endpoint_auth_methods_supported"

// maxMethodsText is the largest part of the methods of a discovery document that
// an error holds, in characters. The document can hold 1 MiB of them.
const maxMethodsText = 200

// tokenAuthStyle returns how the client authenticates at the token endpoint
// of p. It uses HTTP Basic when the discovery document names it or names no
// method, because OpenID Connect Discovery makes it the default. It sends
// the secret in the body only when the document names that method and not
// HTTP Basic. It returns ErrProvider when the document names neither.
func tokenAuthStyle(p *oidc.Provider) (oauth2.AuthStyle, error) {
	var (
		doc     map[string]json.RawMessage
		methods []string
	)

	if err := p.Claims(&doc); err != nil {
		return oauth2.AuthStyleAutoDetect, fmt.Errorf("%w: discovery: %w", ErrProvider, err)
	}

	if raw, ok := doc[authMethodsField]; ok {
		if err := json.Unmarshal(raw, &methods); err != nil {
			return oauth2.AuthStyleAutoDetect, fmt.Errorf("%w: discovery: %s: %w", ErrProvider, authMethodsField, err)
		}
	}

	switch {
	case len(methods) == 0, slices.Contains(methods, authMethodBasic):
		return oauth2.AuthStyleInHeader, nil
	case slices.Contains(methods, authMethodPost):
		return oauth2.AuthStyleInParams, nil
	default:
		return oauth2.AuthStyleAutoDetect, fmt.Errorf(
			"%w: discovery names no supported client authentication method %.*q, want %s or %s",
			ErrProvider, maxMethodsText, strings.Join(methods, " "), authMethodBasic, authMethodPost,
		)
	}
}

// exchangeCode sends the code of a callback to the token endpoint of cfg one
// time. A code works once. So a second request after a timeout gets the
// answer invalid_grant, which hides the timeout, and a provider can treat it
// as a replay. It follows no redirect, which can send the code and the client
// secret to another host.
func exchangeCode(
	ctx context.Context, client *http.Client, cfg *oauth2.Config, code, verifier string,
) (*oauth2.Token, error) {
	// Defense in depth: each constructor sets the style. This check stays so
	// that a new constructor cannot leave the choice to the oauth2 package,
	// which sends the code again after any error.
	if cfg.Endpoint.AuthStyle == oauth2.AuthStyleAutoDetect {
		return nil, fmt.Errorf("%w: the client authentication method is not set", ErrConfig)
	}

	token, err := cfg.Exchange(
		context.WithValue(ctx, oauth2.HTTPClient, exchangeClient(client)), code, oauth2.VerifierOption(verifier),
	)
	if err != nil {
		return nil, exchangeError(err)
	}

	return token, nil
}

// exchangeClient returns a copy of c for the token request: it follows no
// redirect and reads the whole answer in its transport.
func exchangeClient(c *http.Client) *http.Client {
	// Defense in depth: NewPlain gives a client with the same redirect rule.
	// This rule stays so that no constructor can leave it out. It does not rely
	// on the transport, which removes the target of a redirect.
	return noRedirect(&http.Client{
		Transport: wholeAnswer{next: c.Transport}, CheckRedirect: nil, Jar: c.Jar, Timeout: c.Timeout,
	})
}

// wholeAnswer reads the body of each answer before it returns the answer. The
// oauth2 package drops the class of an error that it gets from the body. An
// error of the transport keeps its class, so a timeout stays a timeout.
type wholeAnswer struct {
	next http.RoundTripper
}

// RoundTrip implements http.RoundTripper. It does not wrap an error, because
// url.Error finds a timeout only in the error itself.
//
// It removes the Location header. The net/http package writes a Location that it
// cannot read into its error, and a provider can put the request there.
func (t wholeAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err == nil {
		resp.Header.Del("Location")
		err = readWhole(resp)
	}

	if err != nil {
		return nil, err
	}

	return resp, nil
}

// readWhole replaces the body of resp by its bytes in memory. The transport of
// the client limits their number.
func readWhole(resp *http.Response) error {
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err == nil {
		err = closeErr
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))

	return err
}

// invalidClient is the OAuth error code for a client that the token endpoint does
// not authenticate.
const invalidClient = "invalid_client"

// knownErrorCode reports whether code is an error code that OAuth 2.0 defines.
func knownErrorCode(code string) bool {
	switch code {
	case invalidClient, "invalid_request", "invalid_grant", "unauthorized_client", "unsupported_grant_type",
		"invalid_scope", "server_error", "temporarily_unavailable":
		return true
	default:
		return false
	}
}

// exchangeError returns ErrProvider for a failed code exchange. A provider can
// echo the request, with the code and the client secret, in any part of its
// answer. So the text holds only the HTTP status and an error code that OAuth
// 2.0 defines, or a text for the class of the failure.
func exchangeError(err error) error {
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) || re.Response == nil {
		return newFailedRequest("code exchange", "token endpoint", err)
	}

	status := re.Response.StatusCode

	switch {
	case re.ErrorCode == "":
		return refusedError{err: fmt.Errorf("%w: code exchange: status %d", ErrProvider, status)}
	case !knownErrorCode(re.ErrorCode):
		return refusedError{err: fmt.Errorf(
			"%w: code exchange: status %d, with an error code that OAuth 2.0 does not define", ErrProvider, status,
		)}
	case re.ErrorCode == invalidClient:
		return refusedError{err: fmt.Errorf(
			"%w: code exchange: status %d, error %q: the provider refused the client ID, the client secret or "+
				"the client authentication method; see docs/guides/console-sign-in.md",
			ErrProvider, status, re.ErrorCode,
		)}
	default:
		return refusedError{
			err: fmt.Errorf("%w: code exchange: status %d, error %q", ErrProvider, status, re.ErrorCode),
		}
	}
}

// failedRequestError is a request to the provider with no answer that the client
// can use. Its text holds nothing of cause, which can hold text of the provider.
// Unwrap gives cause, so that the caller finds its class. Do not log cause.
type failedRequestError struct {
	cause error
	step  string
	text  string
}

// newFailedRequest returns the error of the request of step to endpoint that
// failed with cause.
func newFailedRequest(step, endpoint string, cause error) error {
	return failedRequestError{step: step, text: failureText(endpoint, cause), cause: cause}
}

func (e failedRequestError) Error() string {
	return ErrProvider.Error() + ": " + e.step + ": " + e.text
}

func (e failedRequestError) Unwrap() []error { return []error{ErrProvider, e.cause} }

// failureText returns the text for the class of err, a failed request to the
// endpoint of the provider that endpoint names. An error of no known class gets
// a text that holds nothing of it.
func failureText(endpoint string, err error) string {
	if text, ok := tlspolicy.RefusalText(err); ok {
		return text
	}

	// These errors are of this client and hold a fixed text.
	for _, own := range []error{errResponseTooLarge, errDowngrade, errTooManyRedirects} {
		if errors.Is(err, own) {
			return own.Error()
		}
	}

	var (
		netErr  net.Error
		certErr *tls.CertificateVerificationError
	)

	switch {
	case errors.Is(err, context.Canceled):
		return "the request was canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout: the " + endpoint + " did not answer in time"
	case errors.As(err, &certErr):
		return "the server does not trust the certificate of the " + endpoint
	default:
		return connectionText(endpoint, err)
	}
}

// connectionText returns the text for err, a failure of the connection to
// endpoint, or the text for an answer that is not valid.
func connectionText(endpoint string, err error) string {
	var opErr *net.OpError

	switch {
	case errors.As(err, &opErr) && opErr.Op == "dial":
		// A dial comes before the request. Its error holds the address and the
		// error of the system.
		return opErr.Error()
	case errors.As(err, &opErr) && opErr.Op == "proxyconnect":
		return "the HTTP proxy of the server did not connect to the " + endpoint
	case opErr != nil, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection to the " + endpoint + " ended before the answer"
	default:
		return "the answer of the " + endpoint + " is not valid"
	}
}
