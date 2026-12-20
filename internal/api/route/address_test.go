package route_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// countingAudit keeps each refusal entry, so that a test counts them.
type countingAudit struct {
	audit.Store

	mu      sync.Mutex
	entries []audit.Entry
}

func (c *countingAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.entries = append(c.entries, e)

	return e, nil
}

// AppendServer keeps an entry of the installation scope.
func (c *countingAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.entries = append(c.entries, e)

	return e, nil
}

// noNamespaces knows no namespace, so each refusal entry goes to the
// installation scope.
type noNamespaces struct{}

func (noNamespaces) Get(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

func (c *countingAudit) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.entries)
}

// addressAuthorizer answers err for the namespace read of the namespace
// "locked", and allows every other check.
type addressAuthorizer struct {
	identity.Authorizer

	err error
}

func (a addressAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionNamespaceRead && obj.Namespace() == "locked" {
		return a.err
	}

	return nil
}

// TestEnforceChecksTheAddressBeforeTheLookup sends hostile requests straight
// to the address check of an authorized route. A client address that the IP
// allowlist of the namespace refuses gets the refusal before the resolver
// reads anything, with one audit entry, for an object that exists and for one
// that does not. A policy refusal, a path with no namespace and a name that no
// namespace can have reach the resolver, and write no entry here.
func TestEnforceChecksTheAddressBeforeTheLookup(t *testing.T) {
	t.Parallel()

	addressErr := errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)

	cases := []struct {
		name      string
		authzErr  error
		path      string
		wantSteps []string
		wantErr   error
		entries   int
	}{
		{
			"refused address, known object",
			addressErr,
			"/ns/locked/known",
			[]string{"error"},
			ipallow.ErrAddressNotAllowed,
			1,
		},
		{
			"refused address, unknown object",
			addressErr,
			"/ns/locked/absent",
			[]string{"error"},
			ipallow.ErrAddressNotAllowed,
			1,
		},
		{"authorizer error", errAuthzDown, "/ns/locked/known", []string{"error"}, errAuthzDown, 1},
		{
			"policy refusal reaches the route check", identity.ErrDenied, "/ns/locked/known",
			[]string{"resolve", "authorize:ana:target", "serve:ana:target"},
			nil, 0,
		},
		{
			"another namespace", addressErr, "/ns/open/known",
			[]string{"resolve", "authorize:ana:target", "serve:ana:target"},
			nil, 0,
		},
		{
			"a name that no namespace can have", addressErr, "/ns/BAD%20NAME/known",
			[]string{"resolve", "authorize:ana:target", "serve:ana:target"},
			nil, 0,
		},
		{
			"no namespace in the path", addressErr, "/plain/known",
			[]string{"resolve", "authorize:ana:target", "serve:ana:target"},
			nil, 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &countingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

			refusals, err := refusal.New(
				addressAuthorizer{
					Authorizer: nil,
					err:        tc.authzErr,
				},
				store,
				noNamespaces{},
				slog.New(slog.DiscardHandler),
				nil,
			)
			if err != nil {
				t.Fatalf("refusal.New: %v", err)
			}

			var (
				seen []string
				rec  recorder
			)

			g := route.Guard{
				Addresses: nil,
				Tokens:    tokens{Authenticator: nil, seen: &seen},
				Sessions:  nil,
				Refusals:  refusals,
			}

			mux := http.NewServeMux()
			h := route.Enforce(g, rec.write, rec.stepsFor(nil, nil))
			mux.Handle("GET /ns/{namespace}/{object}", h)
			mux.Handle("GET /plain/{object}", h)

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, http.NoBody)
			r.Header.Set("Authorization", "token good")
			mux.ServeHTTP(httptest.NewRecorder(), r)

			if !slices.Equal(rec.steps, tc.wantSteps) {
				t.Errorf("steps = %v, want %v", rec.steps, tc.wantSteps)
			}

			if tc.wantErr != nil && !errors.Is(rec.written, tc.wantErr) {
				t.Errorf("written error = %v, want %v", rec.written, tc.wantErr)
			}

			refusals.Flush(t.Context())

			if got := store.count(); got != tc.entries {
				t.Errorf("audit entries = %d, want %d", got, tc.entries)
			}
		})
	}
}

// lockedAddresses is a policy-free address check that refuses the namespace
// "locked" with err, and allows every other namespace.
type lockedAddresses struct {
	err error
}

func (a lockedAddresses) CheckAddress(_ context.Context, ns namespace.Name) error {
	if ns == "locked" {
		return a.err
	}

	return nil
}

// TestEnforceChecksTheAddressWithNoPolicy sends hostile requests from a
// principal that has no read on the namespace, only a grant on a collection
// or a unit of it, so the policy refuses its namespace read. A client address
// that the allowlist refuses gets the refusal before the resolver reads
// anything, with one audit entry, for an object that exists and for one that
// does not: the answer does not tell whether the object exists.
func TestEnforceChecksTheAddressWithNoPolicy(t *testing.T) {
	t.Parallel()

	addressErr := errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)

	cases := []struct {
		name      string
		addresses route.AddressChecker
		path      string
		wantSteps []string
		wantErr   error
		entries   int
	}{
		{
			"no namespace read, collection grant, refused address, known unit",
			lockedAddresses{err: addressErr},
			"/ns/locked/known",
			[]string{"error"},
			ipallow.ErrAddressNotAllowed, 1,
		},
		{
			"no namespace read, collection grant, refused address, unknown unit",
			lockedAddresses{err: addressErr},
			"/ns/locked/absent",
			[]string{"error"},
			ipallow.ErrAddressNotAllowed, 1,
		},
		{
			"allowlist store error",
			lockedAddresses{err: errAuthzDown},
			"/ns/locked/known",
			[]string{"error"},
			errAuthzDown, 1,
		},
		{
			"allowed address reaches the route check",
			lockedAddresses{err: nil},
			"/ns/locked/known",
			[]string{"resolve", "authorize:ana:target", "serve:ana:target"},
			nil, 0,
		},
		{
			"another namespace",
			lockedAddresses{err: addressErr},
			"/ns/open/known",
			[]string{"resolve", "authorize:ana:target", "serve:ana:target"},
			nil, 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &countingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

			// The policy refuses the namespace read, as for a principal with a
			// grant on a collection or a unit only. The authorizer does not
			// check the address, so only the policy-free check can refuse it.
			refusals, err := refusal.New(
				addressAuthorizer{Authorizer: nil, err: identity.ErrDenied},
				store,
				noNamespaces{},
				slog.New(slog.DiscardHandler),
				nil,
			)
			if err != nil {
				t.Fatalf("refusal.New: %v", err)
			}

			var (
				seen []string
				rec  recorder
			)

			g := route.Guard{
				Addresses: tc.addresses,
				Tokens:    tokens{Authenticator: nil, seen: &seen},
				Sessions:  nil,
				Refusals:  refusals,
			}

			mux := http.NewServeMux()
			mux.Handle("GET /ns/{namespace}/{object}", route.Enforce(g, rec.write, rec.stepsFor(nil, nil)))

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, http.NoBody)
			r.Header.Set("Authorization", "token good")
			mux.ServeHTTP(httptest.NewRecorder(), r)

			if !slices.Equal(rec.steps, tc.wantSteps) {
				t.Errorf("steps = %v, want %v", rec.steps, tc.wantSteps)
			}

			if tc.wantErr != nil && !errors.Is(rec.written, tc.wantErr) {
				t.Errorf("written error = %v, want %v", rec.written, tc.wantErr)
			}

			refusals.Flush(t.Context())

			if got := store.count(); got != tc.entries {
				t.Errorf("audit entries = %d, want %d", got, tc.entries)
			}
		})
	}
}
