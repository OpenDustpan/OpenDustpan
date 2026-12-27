package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/internal/oauth/oauthtest"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Client authentication methods of a token endpoint.
const (
	basicAuth = "client_secret_basic"
	postAuth  = "client_secret_post"
)

// answerLostError is a transport error after the provider handled the request,
// as a timeout of the client gives it.
type answerLostError struct{}

func (answerLostError) Error() string { return "answer lost: timeout" }

// Timeout implements net.Error.
func (answerLostError) Timeout() bool { return true }

// Temporary implements net.Error.
func (answerLostError) Temporary() bool { return true }

// tokenTransport records how the client authenticates at the token endpoint.
// When lose is true, the provider handles each token request, and the client
// gets answerLostError.
type tokenTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	// methods holds the authentication method of each token request.
	methods []string
	lose    bool
}

func (tr *tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost {
		return tr.next.RoundTrip(r) //nolint:wrapcheck // A RoundTripper returns the error of the transport as it is.
	}

	method := postAuth
	if _, _, ok := r.BasicAuth(); ok {
		method = basicAuth
	}

	tr.mu.Lock()
	tr.methods = append(tr.methods, method)
	tr.mu.Unlock()

	resp, err := tr.next.RoundTrip(r)
	if err != nil || !tr.lose {
		return resp, err //nolint:wrapcheck // A RoundTripper returns the error of the transport as it is.
	}

	if err := resp.Body.Close(); err != nil {
		return nil, fmt.Errorf("close the token answer: %w", err)
	}

	return nil, answerLostError{}
}

// sent returns the recorded values.
func (tr *tokenTransport) sent() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	return tr.methods
}

// exchangeSetup is a provider, a client of it and the transport between them.
type exchangeSetup struct {
	provider  *oauthtest.Provider
	client    oauth.MethodClient
	transport *tokenTransport
}

// newExchangeSetup starts a provider of mode with the faults f. The client of
// it loses each token answer when lose is true.
func newExchangeSetup(t *testing.T, mode oauthtest.Mode, f oauthtest.Faults, lose bool) exchangeSetup {
	t.Helper()

	clk := newClock()
	p := oauthtest.New(t, oauthtest.Config{
		Now: clk.Now, ClientID: clientID, ClientSecret: clientSecret, RedirectURI: redirectURI,
		Algorithm: oauthtest.ES256, User: alice(), Mode: mode, Faults: f, TLS: true,
	})

	hc := *p.Client()
	tr := &tokenTransport{next: hc.Transport, mu: sync.Mutex{}, methods: nil, lose: lose}
	hc.Transport = tr

	var (
		client oauth.MethodClient
		err    error
	)

	if mode == oauthtest.ModeOIDC {
		client, err = oauth.NewLazy(oauth.Config{
			HTTPClient: &hc, TLS: tlspolicy.Policy{}, Now: clk.Now, Issuer: p.Issuer(), ClientID: clientID,
			ClientSecret: clientSecret, RedirectURL: redirectURI, Scopes: nil,
		})
	} else {
		client, err = oauth.NewPlain(oauth.PlainConfig{
			HTTPClient: &hc, TLS: tlspolicy.Policy{}, Now: clk.Now, AuthorizationURL: p.AuthorizationEndpoint(),
			TokenURL: p.TokenEndpoint(), UserinfoURL: p.UserinfoEndpoint(), ClientID: clientID,
			ClientSecret: clientSecret, RedirectURL: redirectURI, Scopes: nil,
			Claims: oauth.Claims{Name: "", Username: "", Email: ""},
		})
	}

	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	return exchangeSetup{provider: p, client: client, transport: tr}
}

// finish runs one sign-in up to the end of Finish.
func (s exchangeSetup) finish(t *testing.T) (string, oauth.Pending, error) {
	t.Helper()

	authURL, pending, err := s.client.Begin(t.Context(), oauth.Options{State: "", MaxAge: 0, HasMaxAge: false})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	code := authorize(t, s.provider, authURL).code
	_, err = s.client.Finish(t.Context(), code, pending)

	return code, pending, err
}

// wantOneRequest fails unless the token endpoint got one request, with
// the authentication method want.
func (s exchangeSetup) wantOneRequest(t *testing.T, want string) {
	t.Helper()

	if n := s.provider.TokenRequests(); n != 1 {
		t.Errorf("requests of the token endpoint = %d, want 1", n)
	}

	if sent := s.transport.sent(); len(sent) != 1 || sent[0] != want {
		t.Errorf("methods of the token requests = %q, want one %q", sent, want)
	}
}

func TestFinishUsesTheMethodOfTheProvider(t *testing.T) {
	t.Parallel()

	methods := func(m ...string) oauthtest.Faults {
		return fault(func(f *oauthtest.Faults) { f.AuthMethods = m })
	}

	for _, tc := range []struct {
		name   string
		faults oauthtest.Faults
		mode   oauthtest.Mode
		want   string
	}{
		{name: "no methods", faults: fault(func(f *oauthtest.Faults) { f.NoAuthMethods = true }), mode: oauthtest.ModeOIDC, want: basicAuth},
		{name: "basicAuth only", faults: methods(basicAuth), mode: oauthtest.ModeOIDC, want: basicAuth},
		{name: "post only", faults: methods(postAuth), mode: oauthtest.ModeOIDC, want: postAuth},
		{name: "GitLab", faults: methods(basicAuth, postAuth), mode: oauthtest.ModeOIDC, want: basicAuth},
		{name: "Google", faults: methods(postAuth, basicAuth), mode: oauthtest.ModeOIDC, want: basicAuth},
		{
			name:   "Entra ID",
			faults: methods(postAuth, "private_key_jwt", basicAuth, "self_signed_tls_client_auth"),
			mode:   oauthtest.ModeOIDC, want: basicAuth,
		},
		{name: "post and another", faults: methods("private_key_jwt", postAuth), mode: oauthtest.ModeOIDC, want: postAuth},
		{name: "plain OAuth 2.0", faults: methods(basicAuth), mode: oauthtest.ModeOAuth, want: basicAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newExchangeSetup(t, tc.mode, tc.faults, false)
			if _, _, err := s.finish(t); err != nil {
				t.Fatalf("Finish: %v", err)
			}

			s.wantOneRequest(t, tc.want)
		})
	}
}

// TestFinishSendsTheCodeOnce loses the answer of the token endpoint. The
// provider used the code already, so a second request answers invalid_grant
// and hides the timeout.
func TestFinishSendsTheCodeOnce(t *testing.T) {
	t.Parallel()

	for name, mode := range map[string]oauthtest.Mode{
		"OpenID Connect": oauthtest.ModeOIDC, "plain OAuth 2.0": oauthtest.ModeOAuth,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newExchangeSetup(t, mode, noFaults(), true)
			code, pending, err := s.finish(t)

			s.wantOneRequest(t, basicAuth)

			var lost answerLostError
			if !errors.Is(err, oauth.ErrProvider) || !errors.As(err, &lost) {
				t.Fatalf("Finish error = %v, want ErrProvider with the timeout", err)
			}

			var urlErr *url.Error
			if !errors.As(err, &urlErr) || !urlErr.Timeout() || strings.Contains(err.Error(), "invalid_grant") {
				t.Errorf("Finish error = %v, want a timeout", err)
			}

			checkNoSecret(t, err, code, pending)
		})
	}
}

// TestMethodReportsALostAnswer proves that the sign-in service sees a lost
// token answer as a provider that does not answer, not as a refusal.
func TestMethodReportsALostAnswer(t *testing.T) {
	t.Parallel()

	s := newExchangeSetup(t, oauthtest.ModeOIDC, noFaults(), true)

	_, _, cause := s.finish(t)

	var c stubClient
	c.authURL, c.finish = "https://idp.example/authorize", cause

	if _, err := stubFinish(t, c, false); !errors.Is(err, session.ErrMethodUnavailable) ||
		errors.Is(err, session.ErrMethodRejected) {
		t.Fatalf("Finish error = %v, want ErrMethodUnavailable", err)
	}
}

// TestFinishSendsARefusedClientOnce gives the client a provider that accepts
// only the method that its document does not name. The client does not try it.
func TestFinishSendsARefusedClientOnce(t *testing.T) {
	t.Parallel()

	s := newExchangeSetup(t, oauthtest.ModeOAuth,
		fault(func(f *oauthtest.Faults) { f.AuthMethods = []string{postAuth} }), false)

	code, pending, err := s.finish(t)
	if !errors.Is(err, oauth.ErrProvider) || !strings.Contains(err.Error(), `"invalid_client"`) {
		t.Fatalf("Finish error = %v, want ErrProvider with invalid_client", err)
	}

	s.wantOneRequest(t, basicAuth)
	checkNoSecret(t, err, code, pending)
}

func TestNewRefusesAProviderWithNoSupportedMethod(t *testing.T) {
	t.Parallel()

	for name, methods := range map[string][]string{
		"key only": {"private_key_jwt"}, "none": {"none"}, "empty name": {""}, "other case": {"CLIENT_SECRET_BASIC"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newExchangeSetup(t, oauthtest.ModeOIDC,
				fault(func(f *oauthtest.Faults) { f.AuthMethods = methods }), false)

			_, _, err := s.client.Begin(context.WithoutCancel(t.Context()),
				oauth.Options{State: "", MaxAge: 0, HasMaxAge: false})
			if !errors.Is(err, oauth.ErrProvider) || !strings.Contains(err.Error(), "client authentication method") {
				t.Fatalf("Begin error = %v, want ErrProvider with the method", err)
			}

			if n := s.provider.TokenRequests(); n != 0 {
				t.Errorf("requests of the token endpoint = %d, want 0", n)
			}
		})
	}
}
