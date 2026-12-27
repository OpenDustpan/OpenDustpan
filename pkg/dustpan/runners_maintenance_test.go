package dustpan_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// runnerSeedEntry returns a valid audit entry in the namespace acme for the
// rows that the maintenance tests seed through the store.
func runnerSeedEntry() []audit.Entry {
	return []audit.Entry{{
		At: time.Now().UTC(), Namespace: "acme", Subject: "operator", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-runners", Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "",
		Origin: nil,
	}}
}

// runnerRows holds the IDs of the rows that seedRunnerRows creates.
type runnerRows struct {
	pool   string
	token  string
	runner string
}

// seedRunnerRows creates a pool, an unused join token and a runner of the
// pool in acme.
func seedRunnerRows(t *testing.T, st *sqlite.Store) runnerRows {
	t.Helper()

	ctx := t.Context()
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	now := time.Now().UTC()

	p, err := st.Runners().CreatePool(ctx, runner.Pool{
		PodCheck: "",
		ID:       "", Namespace: "acme", Name: "builds", Purpose: runner.PurposeJobs, Lease: runner.DefaultLease,
		Concurrency: 2, Isolation: []runner.Isolation{runner.IsolationKubernetes},
		GitCredentials: runner.GitCredentials{Mode: runner.GitCredentialsForge, Helper: ""},
		CreatedAt:      now, UpdatedAt: now,
	}, fence, runnerSeedEntry())
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}

	newToken := func(secret string) runner.JoinToken {
		sum := sha256.Sum256([]byte(runner.JoinTokenPrefix + secret))

		tok, tokErr := st.Runners().CreateJoinToken(ctx, runner.JoinToken{
			ID: "", Pool: p.ID, SHA256: hex.EncodeToString(sum[:]), CreatedBy: "operator", CreatedAt: now,
			ExpiresAt: now.Add(time.Hour), UsedAt: time.Time{}, UsedBy: "", RevokedAt: time.Time{},
		}, fence, runnerSeedEntry())
		if tokErr != nil {
			t.Fatalf("create join token: %v", tokErr)
		}

		return tok
	}

	unused := newToken("unused-secret-0123456789")
	used := newToken("used-secret-0123456789")

	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate runner key: %v", err)
	}

	joined, err := st.Runners().Join(ctx, runner.Joining{
		TokenSHA256: used.SHA256,
		Request: runner.JoinRequest{
			Token: "", Name: "linux-1", Kind: runner.KindKubernetes, Isolation: runner.IsolationKubernetes,
			Labels:  map[string]string{},
			Release: runner.Release{Major: 0, Minor: 14, Patch: 0, Pre: ""},
			Key:     runner.Key{Public: pub, CreatedAt: time.Time{}}, Proof: nil,
		},
		At: now,
	}, fence, func(*runner.Joined) []audit.Entry { return runnerSeedEntry() })
	if err != nil {
		t.Fatalf("join runner: %v", err)
	}

	return runnerRows{pool: p.ID, token: unused.ID, runner: joined.Runner.ID}
}

func TestRunnerControlMaintenanceReplay(t *testing.T) {
	t.Parallel()
	st := openSQLite(t)
	h := runnerServerOn(t, st, "https://dustpan.test/", withRunnerStores, func(s *sqlite.Store) dustpan.Option {
		return dustpan.WithIdempotencyStore(s.Idempotency(testWrapper(t)))
	})
	rows := seedRunnerRows(t, st)
	pool := "/api/dustpan/v1/namespaces/acme/runner-pools/" + rows.pool
	sendTo := func(path, key string, status int, replay string) {
		t.Helper()
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			path,
			nil,
		)
		req.Header.Set("Authorization", "token "+runnerAdminToken)
		req.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != status || rec.Header().Get("Idempotent-Replayed") != replay {
			t.Fatalf("%s status %d, want %d with replay %q", path, rec.Code, status, replay)
		}
	}
	send := func(action, key string, status int, replay string) {
		t.Helper()
		sendTo("/api/dustpan/v1/namespaces/acme/runners/"+rows.runner+"/"+action, key, status, replay)
	}
	const key = "maintenance-test"
	send("drain", key, http.StatusNoContent, "")
	send("drain", key, http.StatusNoContent, "true")
	if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}
	waitForRunnerAPIStatus(t, h, http.StatusServiceUnavailable)
	send("drain", key, http.StatusServiceUnavailable, "")
	send("retire", key, http.StatusNoContent, "")
	send("retire", key, http.StatusNoContent, "true")
	// A new key on a retired runner changes nothing and still stores its answer.
	send("retire", "maintenance-test-2", http.StatusNoContent, "")
	send("retire", "maintenance-test-2", http.StatusNoContent, "true")

	revoke := pool + "/join-tokens/" + rows.token + "/revoke"
	for _, newKey := range []string{key, "maintenance-test-2"} {
		sendTo(revoke, newKey, http.StatusNoContent, "")
		sendTo(revoke, newKey, http.StatusNoContent, "true")
	}

	sendTo(pool+"/join-tokens", key, http.StatusServiceUnavailable, "")
}

// TestRunnerManagementInMaintenanceMode proves which routes pass the
// maintenance gate: the retire of a runner and the revoke of a join token,
// which reduce access, and the three lists that name what to retire and to
// revoke. Every other route of the management API answers 503. Join returns
// the runner protocol error.
func TestRunnerManagementInMaintenanceMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   func(rows runnerRows) string
		body   string
		want   int
	}{
		{
			"retire a runner", http.MethodPost,
			func(r runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runners/" + r.runner + "/retire" }, "",
			http.StatusNoContent,
		},
		{
			"revoke a join token", http.MethodPost,
			func(r runnerRows) string {
				return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool + "/join-tokens/" + r.token + "/revoke"
			}, "", http.StatusNoContent,
		},
		{
			"drain a runner", http.MethodPost,
			func(r runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runners/" + r.runner + "/drain" }, "",
			http.StatusServiceUnavailable,
		},
		{
			"create a pool",
			http.MethodPost,
			func(runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runner-pools" },
			`{"name":"other","purpose":"jobs"}`,
			http.StatusServiceUnavailable,
		},
		{
			"update a pool", http.MethodPatch,
			func(r runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool }, `{}`,
			http.StatusServiceUnavailable,
		},
		{
			"delete a pool", http.MethodDelete,
			func(r runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool }, "",
			http.StatusServiceUnavailable,
		},
		{
			"create a join token", http.MethodPost,
			func(r runnerRows) string {
				return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool + "/join-tokens"
			}, `{}`,
			http.StatusServiceUnavailable,
		},
		{
			"list pools",
			http.MethodGet,
			func(runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runner-pools" },
			"",
			http.StatusOK,
		},
		{
			"join with malformed input", http.MethodPost,
			func(runnerRows) string { return "/runner/v1/join" }, "{",
			http.StatusServiceUnavailable,
		},
		{
			"list runners", http.MethodGet,
			func(r runnerRows) string {
				return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool + "/runners"
			}, "",
			http.StatusOK,
		},
		{
			"list join tokens", http.MethodGet,
			func(r runnerRows) string {
				return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool + "/join-tokens"
			}, "",
			http.StatusOK,
		},
		{
			"read a pool", http.MethodGet,
			func(r runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runner-pools/" + r.pool }, "",
			http.StatusServiceUnavailable,
		},
		{
			"retire with another method", http.MethodGet,
			func(r runnerRows) string { return "/api/dustpan/v1/namespaces/acme/runners/" + r.runner + "/retire" }, "",
			http.StatusServiceUnavailable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			st := openSQLite(t)
			h := runnerServerOn(t, st, "https://dustpan.test/", withRunnerStores)

			rows := seedRunnerRows(t, st)

			if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("enter maintenance mode: %v", err)
			}

			waitForRunnerAPIStatus(t, h, http.StatusServiceUnavailable)

			req := httptest.NewRequestWithContext(
				t.Context(), tc.method, tc.path(rows), strings.NewReader(tc.body),
			)
			req.Header.Set("Authorization", "token "+runnerAdminToken)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("%s %s in maintenance mode = %d %s, want %d", tc.method, req.URL.Path, rec.Code,
					rec.Body.String(), tc.want)
			}

			if tc.want == http.StatusServiceUnavailable {
				checkRunnerMaintenanceRefusal(t, rec, req.URL.Path)
			}
		})
	}
}

func checkRunnerMaintenanceRefusal(t *testing.T, rec *httptest.ResponseRecorder, path string) {
	t.Helper()

	for key, want := range map[string]string{
		"Content-Type":  "application/json",
		"Cache-Control": "no-store",
		"Retry-After":   "30",
	} {
		if got := rec.Header().Get(key); got != want {
			t.Errorf("%s in maintenance refusal = %q, want %q", key, got, want)
		}
	}

	const message = "The installation is in maintenance mode. Retry later."

	want := map[string]any{"message": message, "code": float64(503), "errorCode": "maintenance.in-maintenance"}
	if path == "/runner/v1/join" {
		want = map[string]any{"message": message, "code": "unavailable"}
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !maps.Equal(got, want) {
		t.Errorf("maintenance refusal = %s (decode error %v), want %v", rec.Body, err, want)
	}
}

// TestRunnerListsInMaintenanceModeCheckTheCaller proves that a list that passes
// the maintenance gate still checks the caller, and that no list shows the
// secret of a join token or its hash. The tests of the handler check the
// actions of the caller.
func TestRunnerListsInMaintenanceModeCheckTheCaller(t *testing.T) {
	t.Parallel()

	st := openSQLite(t)
	h := runnerServerOn(t, st, "https://dustpan.test/", withRunnerStores)
	rows := seedRunnerRows(t, st)

	if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	waitForRunnerAPIStatus(t, h, http.StatusServiceUnavailable)

	const secret = runner.JoinTokenPrefix + "unused-secret-0123456789"

	sum := sha256.Sum256([]byte(secret))
	pools := "/api/dustpan/v1/namespaces/acme/runner-pools"

	for _, path := range []string{pools, pools + "/" + rows.pool + "/runners", pools + "/" + rows.pool + "/join-tokens"} {
		for name, auth := range map[string]string{
			"no token": "", "an unknown token": "token not-a-token", "a join token": "token " + secret,
		} {
			if rec := getRunnerAPI(t, h, path, auth); rec.Code != http.StatusUnauthorized {
				t.Errorf("GET %s with %s = %d %s, want 401", path, name, rec.Code, rec.Body.String())
			}
		}

		rec := getRunnerAPI(t, h, path, "token "+runnerAdminToken)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s, want 200", path, rec.Code, rec.Body.String())
		}

		body := rec.Body.String()
		if strings.Contains(body, secret) || strings.Contains(body, hex.EncodeToString(sum[:])) {
			t.Errorf("GET %s shows the secret of a join token or its hash", path)
		}
	}
}

// getRunnerAPI sends a GET with auth as the Authorization header, or with no
// such header when auth is empty.
func getRunnerAPI(t *testing.T, h http.Handler, path, auth string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// waitForRunnerAPIStatus polls the read of a pool, which the gate refuses, until the management API
// answers want: the maintenance watcher caches the state for a short time.
func waitForRunnerAPIStatus(t *testing.T, h http.Handler, want int) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for time.Now().Before(deadline) {
		rec := getRunnerAPI(t, h, "/api/dustpan/v1/namespaces/acme/runner-pools/none", "token "+runnerAdminToken)
		if rec.Code == want {
			return
		}

		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-timer.C:
		case <-t.Context().Done():
			timer.Stop()
			t.Fatalf("test ended while waiting for status %d", want)
		}
	}

	t.Fatalf("the management API never answered %d", want)
}
