// Package route holds the route table row and the enforcement wrapper that
// the HTTP APIs share: the authentication of the credential, the
// authorization of each declared action at the point of use, the fixed order
// of these steps, the strict JSON body reader, and the ServeMux that records
// each pattern for the route test. Each API keeps its route table, its
// resolvers, and the authorization rules that only it has.
package route

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The Authorization schemes that a tool-neutral API reads. Both carry an
// access token.
const (
	tokenScheme  = "token "
	bearerScheme = "Bearer "
)

// Guard runs the authentication and the authorization of a request. Tokens
// and Refusals must be set. A nil Sessions refuses every request without an
// Authorization header. A nil Addresses skips the policy-free address check
// before the lookup: the server sets it whenever it keeps IP allowlists.
type Guard struct {
	Tokens   identity.Authenticator
	Sessions *sessionauth.Checker
	Refusals *refusal.Recorder
	// Addresses checks the client address against the IP allowlist of the
	// namespace in the path, before the resolver reads the target. It asks no
	// policy, so a principal that has no read on the namespace gets the same
	// refusal as a principal that has it.
	Addresses AddressChecker
}

// AddressChecker checks the client address in ctx against the IP allowlist
// of the namespace ns, and asks no policy. It returns an error that matches
// ipallow.ErrAddressNotAllowed for an address outside the list, and an
// error for a store failure. ipallow.Gate implements it.
type AddressChecker interface {
	CheckAddress(ctx context.Context, ns namespace.Name) error
}

// Authenticate resolves the credential of r to a principal. It reads the
// "Authorization: token <t>" and the "Authorization: Bearer <t>" header. A
// request with no Authorization header uses the console session cookie, and
// a request with the header never uses the cookie. The caller is the session
// that signed the request in, or nil for an access token: pass it to
// WithCaller. Any other scheme, and an empty token, answer
// identity.ErrUnauthenticated.
func (g Guard) Authenticate(r *http.Request) (identity.Principal, *sessionauth.Caller, error) {
	header := apidesc.Header(r, "Authorization")
	if header == "" {
		p, caller, err := g.Sessions.Authenticate(r)
		if err != nil {
			return identity.Principal{}, nil, err
		}

		return p, &caller, nil
	}

	raw, ok := strings.CutPrefix(header, tokenScheme)
	if !ok {
		raw, ok = strings.CutPrefix(header, bearerScheme)
	}

	if !ok || raw == "" {
		return identity.Principal{}, nil, identity.ErrUnauthenticated
	}

	p, err := g.Tokens.AuthenticateToken(r.Context(), raw)
	if err != nil {
		return identity.Principal{}, nil, err
	}

	return p, nil, nil
}

// WithCaller returns ctx for the request of caller. For a session, it carries
// sessionauth.WithSession and the sign-in of the session, so the checks of a
// fresh sign-in and the audit channel see it. For an access token (a nil
// caller), it returns ctx.
func WithCaller(ctx context.Context, caller *sessionauth.Caller) context.Context {
	if caller == nil {
		return ctx
	}

	ctx = sessionauth.WithSession(ctx)

	return sessionauth.WithSignIn(ctx, sessionauth.SignIn{
		At: caller.Match.Session.AuthTime, Provider: caller.Match.Session.Provider,
	})
}

// errNoAction is the refusal of an authorization with no action to check.
var errNoAction = errors.New("the route declares no action to authorize")

// AuthorizeAll authorizes each action on obj for p, in order, at the point of
// use, and returns the first refusal. The recorder writes the refusal to the
// audit log. An empty list is refused with errNoAction, an error that no class
// knows, so the request answers 500.
func (g Guard) AuthorizeAll(
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	actions []identity.Action,
) error {
	// Defense in depth: Enforce and the route test of each API refuse a row
	// with no action too; this check stays so that a new caller with an empty
	// list never passes without a check.
	if len(actions) == 0 {
		return errNoAction
	}

	for _, action := range actions {
		if err := g.Refusals.Authorize(r.Context(), r, p, action, obj); err != nil {
			return fmt.Errorf("authorize %s: %w", action, err)
		}
	}

	return nil
}

// Mutating reports whether the method of r changes data. A handler must not choose
// its action with it: each row of a route table names its own handler. The mux
// sends HEAD to the row of GET, so a handler that chooses by the method can write
// for HEAD.
func Mutating(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead
}

// DecodeBody decodes one JSON object of at most limit bytes into v. It
// refuses an unknown field, a second value and a body over the limit. The
// error text is fixed: it never holds a part of the body.
func DecodeBody(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return problem.BadRequest(errcode.RequestBodyInvalid,
			"the request body is not readable or is over "+sizeText(limit))
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()

	if err = dec.Decode(v); err != nil || dec.More() {
		return problem.BadRequest(
			errcode.RequestBodyInvalid,
			"the request body must be one JSON object with known fields",
		)
	}

	return nil
}

// The binary units of a size text.
const (
	kib = 1 << 10
	mib = 1 << 20
)

// sizeText names n bytes in the largest binary unit that divides it.
func sizeText(n int64) string {
	switch {
	case n >= mib && n%mib == 0:
		return fmt.Sprintf("%d MiB", n/mib)
	case n >= kib && n%kib == 0:
		return fmt.Sprintf("%d KiB", n/kib)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// Mux is an http.ServeMux that records every pattern registered on it, so the
// route test can list every served route.
type Mux struct {
	servemux *http.ServeMux
	patterns []string
}

// NewMux returns an empty Mux.
func NewMux() *Mux {
	return &Mux{servemux: http.NewServeMux(), patterns: nil}
}

// Handle registers pattern and records it.
func (m *Mux) Handle(pattern string, handler http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.servemux.Handle(pattern, requestid.WithRoute(pattern, handler))
}

// HandleFunc registers pattern and records it.
func (m *Mux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(handler))
}

// ServeHTTP implements http.Handler.
func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.servemux.ServeHTTP(w, r)
}

// Patterns returns a copy of the recorded patterns, in registration order.
func (m *Mux) Patterns() []string {
	return append([]string(nil), m.patterns...)
}
