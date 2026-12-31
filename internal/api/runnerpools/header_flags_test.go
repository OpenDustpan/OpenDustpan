package runnerpools_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/runnerpools"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// headerBehavior is what a route of the management adapter does with the
// three conditional headers. Compare it with the API description and handler.
type headerBehavior struct {
	// body is the JSON body of the probe request, empty for none.
	body string
	// etag is true when a success answer holds the ETag header.
	etag bool
	// ifMatch is true when the route honors the If-Match header.
	ifMatch bool
	// idempotencyKey is true when the route replays the answer for a repeated
	// Idempotency-Key header.
	idempotencyKey bool
}

// noHeaders is the row of a route that sets no ETag, ignores If-Match and
// ignores Idempotency-Key.
func noHeaders(body string) headerBehavior {
	return headerBehavior{body: body, etag: false, ifMatch: false, idempotencyKey: false}
}

// TestHeaderFlagsMatchTheHandler proves, for each route of the management
// adapter, what the handler does with the ETag, If-Match and Idempotency-Key
// headers. A route without a row fails the test, so a route cannot enter
// without a decision about its headers. A row that claims a header behavior
// fails too, until the test has a scenario for it.
//
// A management route is probed as the administrator.
func TestHeaderFlagsMatchTheHandler(t *testing.T) {
	t.Parallel()

	const ns = "/api/dustpan/v1/namespaces/{namespace}"

	withKey := func(body string) headerBehavior {
		row := noHeaders(body)
		row.idempotencyKey = true

		return row
	}
	keyed := withKey("")
	want := map[string]headerBehavior{
		"GET " + ns + "/runner-pools": noHeaders(""),
		"POST " + ns + "/runner-pools": withKey(
			`{"name":"second","purpose":"jobs"}`,
		),
		"GET " + ns + "/runner-pools/{pool}":                          noHeaders(""),
		"PATCH " + ns + "/runner-pools/{pool}":                        withKey(`{"name":"renamed"}`),
		"DELETE " + ns + "/runner-pools/{pool}":                       keyed,
		"GET " + ns + "/runner-pools/{pool}/join-tokens":              noHeaders(""),
		"POST " + ns + "/runner-pools/{pool}/join-tokens":             keyed,
		"POST " + ns + "/runner-pools/{pool}/join-tokens/{id}/revoke": keyed,
		"GET " + ns + "/runner-pools/{pool}/runners":                  noHeaders(""),
		"POST " + ns + "/runners/{runner}/drain":                      keyed,
		"POST " + ns + "/runners/{runner}/retire":                     keyed,
	}

	h := newEnv(t).handler
	checkKeyDeclarations(t, h, want)
	routes := h.Routes()
	if len(routes) != len(want) {
		t.Fatalf("the handler serves %d routes, the test has %d rows", len(routes), len(want))
	}

	for i := range routes {
		rt := routes[i]
		pattern := rt.Method + " " + rt.Path

		row, ok := want[pattern]
		if !ok {
			t.Fatalf("route %s has no header row", pattern)
		}

		t.Run(pattern, func(t *testing.T) {
			t.Parallel()

			if row.idempotencyKey {
				checkKeyedHeaders(t, rt, row)
				return
			}
			if row.ifMatch {
				t.Fatalf("route %s: add a scenario for If-Match or Idempotency-Key, "+
					"as internal/api/jobs/header_flags_test.go does", pattern)
			}

			checkRouteHeaders(t, rt, row)
		})
	}
}

// checkKeyDeclarations proves that the API description names the key for each
// route whose row has it, and for no other route.
func checkKeyDeclarations(t *testing.T, h *runnerpools.Handler, want map[string]headerBehavior) {
	t.Helper()

	ops := h.Operations()
	for i := range ops {
		if ops[i].IdempotencyKey != want[ops[i].Method+" "+ops[i].Path].idempotencyKey {
			t.Errorf("wrong key declaration for %s", ops[i].ID)
		}
	}
}

func checkKeyedHeaders(t *testing.T, rt runnerpools.Route, row headerBehavior) {
	t.Helper()

	if strings.Contains(rt.Path, "/runner-pools") {
		checkPoolReplay(t, rt, row)
	} else {
		checkControlHeaders(t, rt, row)
	}
}

type replayAccess struct {
	namespace.Store

	away    atomic.Bool
	blocked atomic.Bool
}

func (a *replayAccess) CheckAddress(ctx context.Context, name namespace.Name) error {
	if a.blocked.Load() {
		return (refusedAddresses{}).CheckAddress(ctx, name)
	}
	return nil
}

func (a *replayAccess) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	ns, err := a.Store.GetNamespace(ctx, name)
	if a.away.Load() {
		ns.PrimaryInstallation = "elsewhere"
	}
	return ns, err
}

func checkControlHeaders(t *testing.T, rt runnerpools.Route, row headerBehavior) {
	t.Helper()
	var access replayAccess
	log := newTestAudit()
	e := newEnvServing(t, func(t *testing.T) stores {
		t.Helper()
		s := openSQLite(t)
		access.Store = s.namespaces
		s.namespaces = &access
		return s
	}, func(_ stores, opts *serveOptions) {
		opts.mutate = func(cfg *runnerpools.Config) { cfg.AddressGate = &access; cfg.Audit = log }
	})
	pool := e.createPool()
	rn := e.newRunner("builder")
	if status, _ := rn.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatal("join failed")
	}
	op := rt.Path[strings.LastIndex(rt.Path, "/")+1:] + "Runner"
	rt.Path = strings.ReplaceAll(rt.Path, "{runner}", rn.id)
	const key = "header-test-key-1"
	answers := make([]headertest.Answer, 0, 2)
	for _, replay := range []string{"", "true"} {
		ans := probeOn(t, e, rt, row, map[string]string{"Idempotency-Key": key, "If-Match": "stale"})
		if ans.status != http.StatusNoContent || ans.header.Get("Idempotent-Replayed") != replay ||
			ans.header.Get("ETag") != "" {
			t.Fatal("unexpected control headers")
		}
		answers = append(answers, headertest.Answer{Status: ans.status, Header: ans.header, Body: ""})
	}
	headertest.CheckRecord(t, op, answers[0], answers[1])
	checkReplayAccess(
		t, replayEnv{env: e, access: &access, policy: nil, spy: nil, log: log, token: ""},
		keyedRequest{
			method: rt.Method, path: strings.ReplaceAll(rt.Path, "{namespace}", "acme"), body: "", key: key, token: "",
		},
	)
}

// checkReplayAccess proves that a replay of want checks the home and the IP
// allowlist of the namespace again.
func checkReplayAccess(t *testing.T, e replayEnv, want keyedRequest) {
	t.Helper()

	refuse := func(status int, code, message string) {
		t.Helper()
		req := httptest.NewRequestWithContext(
			t.Context(),
			want.method,
			want.path,
			strings.NewReader(want.body),
		)
		req.Header.Set("Authorization", "token "+adminToken)
		req.Header.Set("Idempotency-Key", want.key)
		req.Header.Set("If-Match", "stale")
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		if rec.Code != status || rec.Header().Get("Idempotent-Replayed") != "" {
			t.Fatalf("status %d, want %d without replay", rec.Code, status)
		}
		body := fmt.Sprintf(`{"message":%q,"code":%d,"errorCode":%q}`, message, status, code)
		if strings.TrimSpace(rec.Body.String()) != body {
			t.Fatal("unexpected refusal body")
		}
	}
	e.access.away.Store(true)
	refuse(http.StatusMisdirectedRequest, errcode.NamespaceNotHome, namespace.ErrNotHome.Error())
	e.access.away.Store(false)
	e.access.blocked.Store(true)
	refuse(http.StatusForbidden, errcode.AccessIPNotAllowed, "forbidden")
	checkDenialEntries(t, e.log.denied(), 1, refusal.ReasonPolicy, "acme")
}

// TestControlRefusesAKeyWithoutRecords proves that a handler with no replay
// records refuses a key before it changes the runner.
func TestControlRefusesAKeyWithoutRecords(t *testing.T) {
	t.Parallel()

	e := newEnvServing(t, openSQLite, func(_ stores, opts *serveOptions) {
		opts.mutate = func(cfg *runnerpools.Config) { cfg.Idempotency = nil }
	})
	pool := e.createPool()

	rn := e.newRunner("builder")
	if status, _ := rn.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatal("join failed")
	}

	for _, action := range []string{"drain", "retire"} {
		req := httptest.NewRequestWithContext(
			t.Context(), http.MethodPost, "/api/dustpan/v1/namespaces/acme/runners/"+rn.id+"/"+action, http.NoBody,
		)
		req.Header.Set("Authorization", "token "+adminToken)
		req.Header.Set("Idempotency-Key", "no-records")

		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest ||
			!strings.Contains(rec.Body.String(), errcode.RequestIdempotencyKeyUnsupported) {
			t.Fatalf("%s = %d %s, want 400 %s", action, rec.Code, rec.Body.String(),
				errcode.RequestIdempotencyKeyUnsupported)
		}
	}

	got, err := e.store.runners.Runner(t.Context(), rn.id)
	if err != nil || got.Draining || !got.RetiredAt.IsZero() {
		t.Fatalf("runner after refused requests = %+v, %v, want it unchanged", got, err)
	}
}

// answer is what the handler answers to one probe.
type answer struct {
	status int
	header http.Header
}

// checkRouteHeaders sends the route three requests, each to a new server: a
// plain one, one with a stale If-Match, and one with an Idempotency-Key. It
// compares the answers with the row.
func checkRouteHeaders(t *testing.T, rt runnerpools.Route, row headerBehavior) {
	t.Helper()

	plain := probeRoute(t, rt, row, nil)
	if plain.status == http.StatusPreconditionFailed || plain.status == http.StatusPreconditionRequired {
		t.Fatalf("%s answers %d to a request with no precondition", rt.Path, plain.status)
	}

	if has := plain.header.Get("ETag") != ""; has != row.etag {
		t.Errorf("%s: ETag header present = %t, row says %t", rt.Path, has, row.etag)
	}

	stale := probeRoute(t, rt, row, map[string]string{"If-Match": `"stale-1000"`})
	if stale.status != plain.status {
		t.Errorf("%s with a stale If-Match = %d, want %d: the handler reads a header that the row does not show",
			rt.Path, stale.status, plain.status)
	}

	keyed := probeRoute(t, rt, row, map[string]string{"Idempotency-Key": "header-test-key-1"})
	if keyed.status != plain.status {
		t.Errorf("%s with an Idempotency-Key = %d, want %d: the handler reads a header that the row does not show",
			rt.Path, keyed.status, plain.status)
	}

	if keyed.header.Get("Idempotent-Replayed") != "" {
		t.Errorf("%s answers an Idempotency-Key as a replay, but the row shows no key", rt.Path)
	}
}

// probeRoute sends one request to the route on a new server, with the extra
// headers.
func probeRoute(t *testing.T, rt runnerpools.Route, row headerBehavior, headers map[string]string) answer {
	t.Helper()

	return probeOn(t, newEnv(t), rt, row, headers)
}

func probeOn(t *testing.T, e *env, rt runnerpools.Route, row headerBehavior, headers map[string]string) answer {
	t.Helper()
	path := strings.NewReplacer(
		"{namespace}", "acme", "{pool}", "rp-1", "{id}", "rjt-1", "{runner}", "rn-1",
	).Replace(rt.Path)

	req, err := http.NewRequestWithContext(t.Context(), rt.Method, e.server.URL+path, strings.NewReader(row.body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	if row.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	req.Header.Set("Authorization", "token "+adminToken)

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("send %s %s: %v", req.Method, req.URL.Path, err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}

	return answer{status: resp.StatusCode, header: resp.Header}
}
