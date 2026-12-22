package tfe_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errStoreLost is an outage of the store, as the store adapters report it.
var errStoreLost = fmt.Errorf("begin: %w", namespace.ErrUnavailable)

// checkOutageAnswer checks that rec is a 503 with Retry-After, and that its
// body holds none of the secret texts.
func checkOutageAnswer(t *testing.T, rec *httptest.ResponseRecorder, secrets ...string) {
	t.Helper()

	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d, Retry-After %q, want 503 with a time: %s",
			rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}

	for _, secret := range secrets {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("the answer holds %q", secret)
		}
	}
}

// TestReadWithALostAuditStore proves that a read of secret values whose audit
// entry met an outage answers 503 and no value, and counts the failure.
func TestReadWithALostAuditStore(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"/api/v2/state-versions/sv-test123/download", "/api/v2/state-version-outputs/sv-test123.secret",
	} {
		f := newAuditFixture(t, errStoreLost)

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, auditRequest(t, target))
		checkOutageAnswer(t, rec, "s3cr3t", "seed-lineage")

		if *f.failures != 1 {
			t.Fatalf("%s: failures = %d, want 1", target, *f.failures)
		}
	}
}

// TestRevealWithALostAuditStore proves the same for the reveal of one value.
func TestRevealWithALostAuditStore(t *testing.T) {
	t.Parallel()

	var failures int

	entries := &memRevealAudit{entries: nil, err: errStoreLost, mu: sync.Mutex{}}
	handler := newRevealHandler(
		t, selectiveAuthorizer{deny: map[identity.Action]bool{}}, entries, func() { failures++ },
		slog.New(slog.DiscardHandler),
	)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, sessionPost(
		t, "/api/v2/state-versions/sv-test123/actions/reveal", revealBody(t, revealResultPath(t)),
	))
	checkOutageAnswer(t, rec, "pw-s3cr3t")

	if got := rec.Header().Get("Cache-Control"); got != "no-store" || failures != 1 {
		t.Fatalf("Cache-Control %q, failures %d, want no-store and 1", got, failures)
	}
}

// lostForcedAuthz answers an outage for each check of unit:write-forced after
// the first pass checks, and allows the rest.
type lostForcedAuthz struct {
	selectiveAuthorizer

	pass  int64
	calls *atomic.Int64
}

func (a lostForcedAuthz) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	if action == identity.ActionUnitWriteForced && a.calls.Add(1) > a.pass {
		return errStoreLost
	}

	return nil
}

// switchedCounter counts the writes on the test workspace, which has its
// override switches on.
type switchedCounter struct {
	*writeCounter
}

func (c switchedCounter) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	ws, err := c.writeCounter.GetByID(ctx, id)
	ws.Overrides = namespace.Overrides{Forced: true, Unlocked: true}

	return ws, err
}

// TestOverrideCheckWithALostStore proves that a force-unlock and the declare of
// a state version answer 503 when the store does not answer the check of the
// override action. The write does not go on, and the audit entry names the
// outage. The route of the force-unlock checks the action one time before.
func TestOverrideCheckWithALostStore(t *testing.T) {
	t.Parallel()

	namespaces, err := namespace.NewService(namespace.Config{
		Store: switchedNamespaceStore{stubNamespaceStore: stubNamespaceStore{}}, Now: nil, Installation: "test-region",
	})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	for _, tc := range []struct {
		target string
		body   string
		pass   int64
	}{
		{"/api/v2/workspaces/ws-test123/actions/force-unlock", "", 1},
		{
			"/api/v2/workspaces/ws-test123/state-versions",
			`{"data":{"attributes":{"serial":1,"lineage":"l","md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`, 0,
		},
	} {
		ws, entries := switchedCounter{writeCounter: newWriteCounter()}, newTestAudit()

		h, err := tfe.NewHandler(tfe.Config{
			Registry:      nil,
			Authenticator: tokenAuthenticator{},
			Authorizer: lostForcedAuthz{
				selectiveAuthorizer: selectiveAuthorizer{deny: nil}, pass: tc.pass, calls: &atomic.Int64{},
			},
			AddressGate: nil, Logger: slog.New(slog.DiscardHandler), Namespaces: namespaces, Workspaces: ws,
			OutputChecker: nil, BaseURL: baseurl.Resolver{}, Audit: entries, OnAuditFailure: nil, DenialLimiter: nil,
			Gate: nil, MaxStateBytes: 0, Sessions: nil, SessionPolicy: nil,
			StateGuard: stategate.Off("the test keeps no gates"), Placer: testPlacer(), Pools: nil,
		})
		if err != nil {
			t.Fatalf("handler: %v", err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.target, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer test-token")

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		checkOutageAnswer(t, rec)

		if ws.count() != 0 {
			t.Fatalf("%s: %d writes, want 0", tc.target, ws.count())
		}

		got := entries.entries
		if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied ||
			got[0].Action != string(identity.ActionUnitWriteForced) ||
			!strings.HasPrefix(got[0].Reason, refusal.ReasonStoreLost) {
			t.Fatalf("%s: audit entries = %+v, want one that names the outage", tc.target, got)
		}
	}
}
