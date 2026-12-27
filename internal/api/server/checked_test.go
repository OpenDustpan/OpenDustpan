package server_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// testHandler is the handler of the adapter with the check of the success
// statuses on its answers: a test fails when a handler answers a success
// status that the description does not give.
//
// It also keeps the access cookie of each session, as a browser does: a
// request with a session cookie and no access cookie gets the access cookie
// that the handler set last for that session. A test that must send no access
// cookie calls the embedded Handler directly.
type testHandler struct {
	*apiserver.Handler

	served http.Handler
	jar    *accessJar
}

// accessJar holds the access cookie of each session secret.
type accessJar struct {
	sealer  session.Sealer
	cookies map[string]string
	mu      sync.Mutex
}

// ServeHTTP serves with the check and the access cookie of the session.
func (h testHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sess, err := r.Cookie(apiserver.SessionCookie)
	if err != nil {
		sess = nil
	}

	if _, noAccess := r.Cookie(session.AccessCookie); noAccess != nil && sess != nil && h.jar != nil {
		if value, ok := h.jar.get(sess.Value); ok {
			r.AddCookie(&http.Cookie{
				Name: session.AccessCookie, Value: value, Secure: true, HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
		}
	}

	h.served.ServeHTTP(w, r)

	if h.jar != nil {
		h.jar.keep(sess, w.Header())
	}
}

// get returns the access cookie of the session secret key.
func (j *accessJar) get(key string) (string, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()

	v, ok := j.cookies[key]

	return v, ok
}

// put keeps the access cookie value of the session secret key.
func (j *accessJar) put(key, value string) {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.cookies[key] = value
}

// keep keeps the access cookie that an answer sets, for the session cookie
// that the answer sets, else for the session cookie sess of the request.
func (j *accessJar) keep(sess *http.Cookie, h http.Header) {
	key, access := "", ""
	if sess != nil {
		key = sess.Value
	}

	for _, line := range h.Values("Set-Cookie") {
		c, err := http.ParseSetCookie(line)
		if err != nil {
			continue
		}

		switch c.Name {
		case apiserver.SessionCookie:
			key = c.Value
		case session.AccessCookie:
			access = c.Value
		default:
			// Another cookie belongs to no session.
		}
	}

	if key != "" && access != "" {
		j.put(key, access)
	}
}

// seal seals the access cookie of a session that a sign-in with the method
// how started, and keeps it for the session secret. The cookie is issued at
// the start of the session, on the clock of the session service.
func (h testHandler) seal(t *testing.T, sess *session.Session, key string, how sessionauth.SignInMethod) {
	t.Helper()

	h.sealAt(t, sess, key, how, sess.CreatedAt)
}

// sealAt is seal with the cookie issued at issued.
func (h testHandler) sealAt(
	t *testing.T, sess *session.Session, key string, how sessionauth.SignInMethod, issued time.Time,
) {
	t.Helper()

	if h.jar == nil || h.jar.sealer == nil {
		return
	}

	now := issued.UTC().Truncate(time.Millisecond)

	value, err := h.jar.sealer.SealAccess(t.Context(), session.AccessClaims{
		Claims: sessionauth.ClaimsOf(*sess, how, now), IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime),
		KeyID: "",
	})
	if err != nil {
		t.Fatalf("seal the access cookie: %v", err)
	}

	h.jar.put(key, value)
}

// newCheckedHandler is NewHandler with the check of the success statuses.
func newCheckedHandler(t *testing.T, cfg *apiserver.Config) (testHandler, error) {
	t.Helper()

	// Many fixtures set or clear the sign-in after they fill the config. The
	// condition follows the sign-in here; TestNewHandlerRefusesAConditionThat
	// DoesNotMatch checks the refusal of a mismatch.
	if cfg != nil && (cfg.SignIn != nil) != cfg.ConsoleSignIn.On() {
		cfg.ConsoleSignIn = consolesignin.NoPublicURL
		if cfg.SignIn != nil {
			cfg.ConsoleSignIn = consolesignin.Stored
		}
	}

	h, err := apiserver.NewHandler(cfg)
	if err != nil {
		return testHandler{Handler: nil, served: nil, jar: nil}, err
	}

	var sealer session.Sealer
	if cfg.SignIn != nil {
		sealer = cfg.SignIn.Sealer
	}

	jar := &accessJar{sealer: sealer, cookies: map[string]string{}, mu: sync.Mutex{}}

	return testHandler{Handler: h, served: apidesctest.CheckStatus(t, h), jar: jar}, nil
}

// testCursors returns the wrapper that seals the cursor of a page in a test.
func testCursors(t *testing.T) *secret.BuiltinWrapper {
	t.Helper()

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("cursor wrapper: %v", err)
	}

	return wrapper
}

// kindOnlyMethod is a sign-in method that has a kind and starts no sign-in. A
// fixture whose sessions name a provider uses it, so that the fresh step
// knows the method of the provider.
type kindOnlyMethod struct {
	kind session.MethodKind
}

// Kind implements session.RedirectMethod.
func (m kindOnlyMethod) Kind() session.MethodKind { return m.kind }

// Begin implements session.RedirectMethod: it starts no sign-in.
func (kindOnlyMethod) Begin(context.Context, session.BeginInput) (session.Redirect, error) {
	return session.Redirect{}, session.ErrMethodUnavailable
}

// Finish implements session.RedirectMethod: it finishes no sign-in.
func (kindOnlyMethod) Finish(context.Context, session.Callback) (session.Assertion, error) {
	return session.Assertion{}, session.ErrMethodUnavailable
}

// corpProviders returns the OpenID Connect provider "corp" of the sessions of
// a fixture.
func corpProviders() []apiserver.SignInProvider {
	return []apiserver.SignInProvider{
		{
			Method: kindOnlyMethod{
				kind: session.MethodOIDC,
			},
			Header:      nil,
			ID:          "corp",
			DisplayName: "Corp",
			Issuer:      "",
			ClientID:    "",
			Scopes:      nil,
			AutoCreate:  false,
			Stored:      false,
		},
	}
}
