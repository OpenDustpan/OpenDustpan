package runnerpools_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/api/runnerpools"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/runner"
)

// recordSpy keeps the answer that the store returns for a repeated key, which
// is what the server stored.
type recordSpy struct {
	idempotency.Store

	mu     sync.Mutex
	stored *idempotency.Answer
}

func (s *recordSpy) Begin(
	ctx context.Context, ref idempotency.Ref, body []byte, now time.Time, opts ...idempotency.BeginOption,
) (idempotency.Result, error) {
	res, err := s.Store.Begin(ctx, ref, body, now, opts...)
	if err == nil && res.Outcome == idempotency.Replayed {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.stored = &res.Answer
	}

	return res, err
}

func (s *recordSpy) answer(t *testing.T) idempotency.Answer {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stored == nil {
		t.Fatal("the store returned no stored answer")
	}

	return *s.stored
}

// keyedAnswer is the answer to a request with a key.
type keyedAnswer struct {
	Header   http.Header
	Body     string
	replayed string
	Status   int
}

func (a keyedAnswer) answer() headertest.Answer {
	return headertest.Answer{Status: a.Status, Header: a.Header, Body: a.Body}
}

// keyedRequest is a request of the administrator with a key.
type keyedRequest struct{ method, path, body, key string }

func sendKeyed(t *testing.T, e *env, want keyedRequest) keyedAnswer {
	t.Helper()

	req, err := http.NewRequestWithContext(
		t.Context(), want.method, e.server.URL+want.path, strings.NewReader(want.body),
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Authorization", "token "+adminToken)
	req.Header.Set("Idempotency-Key", want.key)
	req.Header.Set("If-Match", "stale")

	resp, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("send %s %s: %v", want.method, want.path, err)
	}

	raw, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read body: %v, close: %v", err, closeErr)
	}

	return keyedAnswer{
		Status: resp.StatusCode, Header: resp.Header, Body: string(raw),
		replayed: resp.Header.Get("Idempotent-Replayed"),
	}
}

// replayEnv is a server with a pool and an unused join token, whose replay
// records and access checks the test can see and change.
type replayEnv struct {
	*env

	access *replayAccess
	spy    *recordSpy
	log    *testAudit
	token  string
}

func newReplayEnv(t *testing.T) replayEnv {
	t.Helper()

	access := new(replayAccess)
	spy := &recordSpy{Store: nil, mu: sync.Mutex{}, stored: nil}
	log := newTestAudit()
	e := newEnvServing(t, func(t *testing.T) stores {
		t.Helper()

		s := openSQLite(t)
		access.Store, spy.Store = s.namespaces, s.records
		s.namespaces, s.records = access, spy

		return s
	}, func(_ stores, opts *serveOptions) {
		opts.mutate = func(cfg *runnerpools.Config) { cfg.AddressGate = access; cfg.Audit = log }
	})
	e.createPool()

	var tok struct {
		ID string `json:"id"`
	}

	status, raw := e.admin(http.MethodPost, "/api/dustpan/v1/namespaces/acme/runner-pools/prod/join-tokens", nil)
	if status != http.StatusCreated {
		t.Fatalf("create join token = %d", status)
	}

	decode(t, raw, &tok)

	return replayEnv{env: e, access: access, spy: spy, log: log, token: tok.ID}
}

// checkPoolReplay sends one keyed write of a pool or a join token two times.
// The second answer is the first one, or 409 with the ID of the join token, and
// the write runs one time.
func checkPoolReplay(t *testing.T, rt runnerpools.Route, row headerBehavior) {
	t.Helper()

	e := newReplayEnv(t)
	id := operationID(t, e.env, rt)
	// The path names the pool by its name, so a rename and a delete take away
	// what the path of the second request names.
	req := keyedRequest{
		method: rt.Method, body: row.body, key: "pool-replay-key",
		path: strings.NewReplacer("{namespace}", "acme", "{pool}", "prod", "{id}", e.token).Replace(rt.Path),
	}

	answers := sendTwice(t, e.env, req)
	first, again := answers[0], answers[1]
	headertest.CheckRecord(t, id, first.answer(), again.answer())

	if headertest.KeptRecords()[id] == headertest.KeptObjectID {
		checkSecretReplay(t, first, again, e.spy.answer(t))
	} else if again.replayed != "true" || again.Body != first.Body ||
		again.Header.Get("Content-Type") != first.Header.Get("Content-Type") {
		t.Fatalf("replay = %q %s, want the first answer %s", again.replayed, again.Body, first.Body)
	}

	other := req
	other.body = `{"other":true}`

	refused := sendKeyed(t, e.env, other)
	if refused.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(refused.Body, errcode.RequestIdempotencyKeyReused) {
		t.Fatalf("the key with another body = %d %s, want 422", refused.Status, refused.Body)
	}

	checkReplayAccess(t, e, req)
}

// sendTwice sends req two times and proves that only the first one writes. It
// returns the two answers in order.
func sendTwice(t *testing.T, e *env, req keyedRequest) [2]keyedAnswer {
	t.Helper()

	before := countObjects(t, e)
	first := sendKeyed(t, e, req)
	after := countObjects(t, e)
	again := sendKeyed(t, e, req)

	if first.Status >= http.StatusMultipleChoices || first.replayed != "" || first.Header.Get("ETag") != "" {
		t.Fatalf("first answer = %d, replayed %q", first.Status, first.replayed)
	}

	if after.audits != before.audits+1 {
		t.Fatalf("the first request wrote %d audit entries, want 1", after.audits-before.audits)
	}

	if got := countObjects(t, e); got != after {
		t.Fatalf("the second request changed %+v to %+v", after, got)
	}

	return [2]keyedAnswer{first, again}
}

// checkSecretReplay proves that neither the replay nor the record holds the
// secret of a join token.
func checkSecretReplay(t *testing.T, first, again keyedAnswer, stored idempotency.Answer) {
	t.Helper()

	var made struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}

	decode(t, []byte(first.Body), &made)

	if !strings.HasPrefix(made.Token, runner.JoinTokenPrefix) || made.ID == "" {
		t.Fatal("the first answer holds no join token")
	}

	if again.replayed != "" || !strings.Contains(again.Body, `"objectID":"`+made.ID+`"`) {
		t.Fatalf("replay = %s, want the ID %s of the join token", again.Body, made.ID)
	}

	secret := strings.TrimPrefix(made.Token, runner.JoinTokenPrefix)
	if strings.Contains(again.Body+fmt.Sprint(again.Header), secret) {
		t.Fatal("the replay holds the secret")
	}

	if len(stored.Body) != 0 || strings.Contains(fmt.Sprintf("%+v", stored), secret) {
		t.Fatal("the record holds a body or the secret")
	}
}

func operationID(t *testing.T, e *env, rt runnerpools.Route) string {
	t.Helper()

	ops := e.handler.Operations()
	for i := range ops {
		if ops[i].Method == rt.Method && ops[i].Path == rt.Path {
			return ops[i].ID
		}
	}

	t.Fatalf("no operation for %s %s", rt.Method, rt.Path)

	return ""
}

// objectCount counts what a write of a pool or a join token can change.
type objectCount struct{ pools, tokens, revoked, audits int }

func countObjects(t *testing.T, e *env) objectCount {
	t.Helper()

	pools, err := e.store.runners.Pools(t.Context(), "acme")
	if err != nil {
		t.Fatalf("Pools: %v", err)
	}

	out := objectCount{pools: len(pools), tokens: 0, revoked: 0, audits: 0}

	for i := range pools {
		tokens, tokenErr := e.store.runners.JoinTokens(t.Context(), pools[i].ID)
		if tokenErr != nil {
			t.Fatalf("JoinTokens: %v", tokenErr)
		}

		out.tokens += len(tokens)

		for k := range tokens {
			if !tokens[k].RevokedAt.IsZero() {
				out.revoked++
			}
		}
	}

	list, err := e.store.audit.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || list.More {
		t.Fatalf("list audit entries: more %t, %v", list.More, err)
	}

	out.audits = len(list.Entries)

	return out
}

// TestPoolWritesRefuseAKeyWithoutRecords proves that a handler with no replay
// records refuses a key before the write.
func TestPoolWritesRefuseAKeyWithoutRecords(t *testing.T) {
	t.Parallel()

	e := newEnvServing(t, openSQLite, func(_ stores, opts *serveOptions) {
		opts.mutate = func(cfg *runnerpools.Config) { cfg.Idempotency = nil }
	})
	e.createPool()
	e.joinToken("prod")

	before := countObjects(t, e)
	base := "/api/dustpan/v1/namespaces/acme/runner-pools"

	for _, req := range []keyedRequest{
		{method: http.MethodPost, path: base, body: `{"name":"second","purpose":"jobs"}`, key: "no-records"},
		{method: http.MethodPatch, path: base + "/prod", body: `{"name":"renamed"}`, key: "no-records"},
		{method: http.MethodDelete, path: base + "/prod", body: "", key: "no-records"},
		{method: http.MethodPost, path: base + "/prod/join-tokens", body: "", key: "no-records"},
		{method: http.MethodPost, path: base + "/prod/join-tokens/rjt-1/revoke", body: "", key: "no-records"},
	} {
		got := sendKeyed(t, e, req)
		if got.Status != http.StatusBadRequest ||
			!strings.Contains(got.Body, errcode.RequestIdempotencyKeyUnsupported) {
			t.Fatalf("%s %s = %d %s, want 400", req.method, req.path, got.Status, got.Body)
		}
	}

	if after := countObjects(t, e); after != before {
		t.Fatalf("a refused request changed %+v to %+v", before, after)
	}
}
