package tfe_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// The pools of the agent token tests. The test namespace store holds acme
// only, so the refusal entries land in acme.
const (
	acmePoolID   = "rp-acme0123456789abcdef"
	globexPoolID = "rp-globex0123456789abcd"
	unknownPool  = "rp-unknown0123456789ab"
)

// agentPoolPath returns the path of the agent token create of the pool id.
func agentPoolPath(id string) string {
	return "/api/v2/agent-pools/" + id + "/authentication-tokens"
}

// stubPools is the read-only pool lookup of the agent token tests. It holds
// the pools by ID, answers err for every read when err is set, and counts
// the reads. It has no write method, so no request can store a token
// through it.
type stubPools struct {
	mu    sync.Mutex
	pools map[string]runner.Pool
	err   error
	reads int
}

func (s *stubPools) Pool(_ context.Context, id string) (runner.Pool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reads++

	if s.err != nil {
		return runner.Pool{}, s.err
	}

	p, ok := s.pools[id]
	if !ok {
		return runner.Pool{}, fmt.Errorf("pool %s: %w", id, runner.ErrNotFound)
	}

	return p, nil
}

// readCount returns the number of reads.
func (s *stubPools) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.reads
}

// testPool returns a pool for jobs with the ID id in the namespace ns.
func testPool(id string, ns namespace.Name) runner.Pool {
	return runner.Pool{
		PodCheck: "",
		ID:       id, Namespace: ns, Name: "prod", Purpose: runner.PurposeJobs, Lease: 0, Concurrency: 0,
		Isolation: nil, GitCredentials: runner.GitCredentials{Mode: "", Helper: ""},
		CreatedAt: time.Time{}, UpdatedAt: time.Time{},
	}
}

// newStubPools returns the lookup with the pool of acme and the pool of
// globex.
func newStubPools() *stubPools {
	return &stubPools{
		mu: sync.Mutex{},
		pools: map[string]runner.Pool{
			acmePoolID:   testPool(acmePoolID, "acme"),
			globexPoolID: testPool(globexPoolID, "globex"),
		},
		err:   nil,
		reads: 0,
	}
}

// runnerGrants allows namespace:read and namespace:manage-runners on the
// namespaces in manage, and namespace:read alone on the namespaces in read.
// It denies everything else.
type runnerGrants struct {
	manage map[namespace.Name]bool
	read   map[namespace.Name]bool
}

func (g runnerGrants) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	ns := obj.Namespace()

	switch {
	case g.manage[ns] && (action == identity.ActionNamespaceManageRunners || action == identity.ActionNamespaceRead):
		return nil
	case g.read[ns] && action == identity.ActionNamespaceRead:
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

// ListObjects gives an administrator every object and any other principal none.
func (runnerGrants) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// newAgentTokenHandler returns a production Handler with the Authorizer
// authz, the pool lookup pools and the audit store entries.
func newAgentTokenHandler(
	t *testing.T, authz identity.Authorizer, pools runner.PoolReader, entries *testAudit,
) *tfe.Handler {
	t.Helper()

	return newAgentTokenHandlerWith(t, authz, pools, entries, nil)
}

// newAgentTokenHandlerWith is newAgentTokenHandler with the session cookie
// check sessions. Nil accepts access tokens only.
func newAgentTokenHandlerWith(
	t *testing.T, authz identity.Authorizer, pools runner.PoolReader, entries *testAudit,
	sessions *sessionauth.Checker,
) *tfe.Handler {
	t.Helper()

	return newAgentTokenHandlerOf(t, agentTokenParts{
		authz: authz, pools: pools, entries: entries, sessions: sessions, gate: nil,
	})
}

// newAgentTokenHandlerGate is newAgentTokenHandler over the stub pools, with
// the address gate gate.
func newAgentTokenHandlerGate(
	t *testing.T, authz identity.Authorizer, gate tfe.AddressGate, entries *testAudit,
) *tfe.Handler {
	t.Helper()

	return newAgentTokenHandlerOf(t, agentTokenParts{
		authz: authz, pools: newStubPools(), entries: entries, sessions: nil, gate: gate,
	})
}

// agentTokenParts are the parts of a handler of the agent token tests.
type agentTokenParts struct {
	authz    identity.Authorizer
	pools    runner.PoolReader
	entries  *testAudit
	sessions *sessionauth.Checker
	gate     tfe.AddressGate
}

// newAgentTokenHandlerOf returns a production Handler of parts.
func newAgentTokenHandlerOf(t *testing.T, parts agentTokenParts) *tfe.Handler {
	t.Helper()

	authz, pools, entries, sessions := parts.authz, parts.pools, parts.entries, parts.sessions

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  tokenAuthenticator{},
		Authorizer:     authz,
		AddressGate:    parts.gate,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     stubWorkspaces{},
		OutputChecker:  newTestOutputChecker(t, authz, stubWorkspaces{}),
		BaseURL:        baseurl.Resolver{},
		Audit:          entries,
		Gate:           nil,
		MaxStateBytes:  0,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       sessions,
		SessionPolicy:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         testPlacer(),
		Pools:          pools,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// agentTokenAnswer is the decoded answer of one agent token request.
type agentTokenAnswer struct {
	status int
	code   string
	detail string
	body   string
}

// agentTokenError is one entry of the JSON:API error document of an answer.
type agentTokenError struct {
	Status string `json:"status"`
	Code   string `json:"code"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// agentTokenDocument is the answer document: it holds data only when the
// server returns a token.
type agentTokenDocument struct {
	Data   json.RawMessage   `json:"data"`
	Errors []agentTokenError `json:"errors"`
}

// postAgentToken sends the agent token create of the tool for the pool id
// with the test token, and decodes the JSON:API error document.
func postAgentToken(t *testing.T, handler http.Handler, id string) agentTokenAnswer {
	t.Helper()

	body := `{"data":{"type":"authentication-tokens","attributes":{"description":"agent"}}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, agentPoolPath(id), strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/vnd.api+json")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Type"); got != "application/vnd.api+json" {
		t.Fatalf("media type = %q, want the JSON:API media type (body %s)", got, rec.Body.String())
	}

	var doc agentTokenDocument
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode the answer: %v (body %s)", err, rec.Body.String())
	}

	// No answer holds a token: every answer is an error document.
	if len(doc.Data) != 0 || len(doc.Errors) != 1 {
		t.Fatalf("answer = %s, want one JSON:API error and no data", rec.Body.String())
	}

	if doc.Errors[0].Status != strconv.Itoa(rec.Code) || doc.Errors[0].Title == "" {
		t.Fatalf("error entry = %+v, want the status %d and a title", doc.Errors[0], rec.Code)
	}

	return agentTokenAnswer{
		status: rec.Code, code: doc.Errors[0].Code, detail: doc.Errors[0].Detail, body: rec.Body.String(),
	}
}

// refusalEntries returns the entries of entries that record the refusal of
// an agent token create.
func refusalEntries(entries *testAudit) []audit.Entry {
	entries.mu.Lock()
	defer entries.mu.Unlock()

	var out []audit.Entry

	for i := range entries.entries {
		if strings.Contains(entries.entries[i].Reason, "TFE agent token") {
			out = append(out, entries.entries[i])
		}
	}

	return out
}

// checkNoStoredToken fails when entries hold an entry that is not a denial:
// a stored token would write a success entry.
func checkNoStoredToken(t *testing.T, entries *testAudit) {
	t.Helper()

	entries.mu.Lock()
	defer entries.mu.Unlock()

	for i := range entries.entries {
		if entries.entries[i].Outcome != audit.OutcomeDenied {
			t.Fatalf("audit entry %d has the outcome %q, want only denials", i, entries.entries[i].Outcome)
		}
	}
}

// checkUnknownPool proves that an unknown pool ID gets the JSON:API
// not-found and no refusal entry.
func checkUnknownPool(t *testing.T) {
	t.Helper()

	entries := newTestAudit()
	grants := runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}
	got := postAgentToken(t, newAgentTokenHandler(t, grants, newStubPools(), entries), unknownPool)

	if got.status != http.StatusNotFound || got.code != errcode.RunnerNotFound {
		t.Fatalf("answer = %d %s, want %d %s (%s)", got.status, got.code, http.StatusNotFound,
			errcode.RunnerNotFound, got.body)
	}

	if len(refusalEntries(entries)) != 0 {
		t.Fatal("an unknown pool wrote the refusal entry")
	}

	checkNoStoredToken(t, entries)
}

// checkNoGrant proves that a caller without namespace:manage-runners on the
// namespace of the pool gets 403 and not the refusal.
func checkNoGrant(t *testing.T) {
	t.Helper()

	entries := newTestAudit()
	grants := runnerGrants{manage: nil, read: map[namespace.Name]bool{"acme": true}}
	got := postAgentToken(t, newAgentTokenHandler(t, grants, newStubPools(), entries), acmePoolID)

	if got.status != http.StatusForbidden || got.code == errcode.RunnerTFEAgentTokenRefused {
		t.Fatalf("answer = %d %s, want %d without the refusal code (%s)", got.status, got.code,
			http.StatusForbidden, got.body)
	}

	if len(refusalEntries(entries)) != 0 {
		t.Fatal("a caller without the grant wrote the refusal entry")
	}

	checkNoStoredToken(t, entries)
}

// checkRefusal proves that a holder of the grant gets the refusal that names
// the join-token route of the pool, and that the refusal has its entry.
func checkRefusal(t *testing.T) {
	t.Helper()

	entries := newTestAudit()
	grants := runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}
	got := postAgentToken(t, newAgentTokenHandler(t, grants, newStubPools(), entries), acmePoolID)

	if got.status != http.StatusForbidden || got.code != errcode.RunnerTFEAgentTokenRefused {
		t.Fatalf("answer = %d %s, want %d %s (%s)", got.status, got.code, http.StatusForbidden,
			errcode.RunnerTFEAgentTokenRefused, got.body)
	}

	want := "POST /api/dustpan/v1/namespaces/acme/runner-pools/" + acmePoolID + "/join-tokens"
	if !strings.Contains(got.detail, want) {
		t.Fatalf("detail = %q, want it to name %q", got.detail, want)
	}

	refusals := refusalEntries(entries)
	if len(refusals) != 1 {
		t.Fatalf("refusal entries = %d, want 1", len(refusals))
	}

	e := refusals[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionNamespaceManageRunners) ||
		e.Namespace != "acme" || e.Subject != "tester" {
		t.Fatalf("refusal entry = %+v, want a denied namespace:manage-runners entry of tester in acme", e)
	}

	checkNoStoredToken(t, entries)
}

// TestTfeAgentTokenRefused proves the order of the answers of the agent token
// create: an unknown pool ID gets the JSON:API not-found, a caller without
// namespace:manage-runners on the namespace of the pool gets 403, and a
// holder of the grant gets the refusal that names the join-token route, with
// an audit entry. No case stores a token.
func TestTfeAgentTokenRefused(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{name: "unknown pool ID", check: checkUnknownPool},
		{name: "no manage-runners grant", check: checkNoGrant},
		{name: "refused with the join-token route", check: checkRefusal},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.check(t)
		})
	}
}
