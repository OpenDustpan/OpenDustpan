package dustpan_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

const startupAPI = "/api/dustpan/v1/namespaces/acme/"

func TestJobInventoryOnStartup(t *testing.T) {
	t.Parallel()

	for name, database := range adoptedStoreOpeners() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dsn := database(t)
			now := startupClock(t)
			f, closeFirst := startJobInventory(t, dsn, now)
			status, _ := serveServerAPI(t, f, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`)
			if status != http.StatusCreated {
				t.Fatalf("create namespace = %d, want 201", status)
			}
			runner := joinStartupPool(t, f, now)
			canceled := queueStartupPlan(t, f, "control")
			mustDo(
				t,
				f,
				call{
					method: http.MethodPost,
					path:   startupAPI + "jobs/" + canceled + "/cancel",
					body:   `{"reason":"startup control"}`,
				},
				http.StatusOK,
			)
			live := queueStartupPlan(t, f, "web")
			work := runner.poll(0)
			if work == nil || work.Job != live || !work.ExpiresAt.After(now()) {
				t.Fatal("want a live claim for the web job")
			}
			checkStartupInventory(t, f, "running")
			runner.srv.Close()
			closeFirst()

			reopened, _ := startJobInventory(t, dsn, now)
			checkStartupJob(t, reopened, canceled, "canceled")
			checkStartupJob(t, reopened, live, "running")
			checkStartupInventory(t, reopened, "running")
			runner.srv = reopened.server
			runner.release(work.Operation)
			checkStartupInventory(t, reopened, "")
		})
	}
}

// startupClock returns the clock of a new SQLite store, which is the clock of
// the machine.
func startupClock(t *testing.T) func() time.Time {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "clock.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return flowClock(t, st)
}

func startJobInventory(t *testing.T, dsn string, now func() time.Time) (fixture, func()) {
	t.Helper()

	st := openAdoptedStore(t, dsn)
	closeStore := sync.OnceFunc(func() {
		if err := st.Close(); err != nil {
			t.Fatalf("close store: %v", err)
		}
	})
	t.Cleanup(closeStore)

	srv := newAdoptingServer(t, st, dustpan.WithClock(now), dustpan.WithPublicURL("https://dustpan.test/"))
	closeServer := sync.OnceFunc(func() {
		if err := srv.Close(); err != nil {
			t.Fatalf("close server: %v", err)
		}
	})
	t.Cleanup(closeServer)

	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)

	// The server leaves a caller-owned store open.
	closeAll := func() {
		ts.Close()
		closeServer()
		closeStore()
	}
	return fixture{store: nil, server: ts, srv: srv}, closeAll
}

func startupCreate(t *testing.T, f fixture, path, body string, out any) {
	t.Helper()

	code, data := f.do(t, http.MethodPost, startupAPI+path, adminToken, body)
	if code != http.StatusCreated {
		t.Fatalf("create %s = %d, want 201", path, code)
	}
	if err := json.Unmarshal([]byte(data), out); err != nil {
		t.Fatalf("decode response from %s: %v", path, err)
	}
}

func joinStartupPool(t *testing.T, f fixture, now func() time.Time) *flowRunner {
	t.Helper()

	var pool struct {
		ID string `json:"id"`
	}
	startupCreate(t, f, "runner-pools", `{"name":"builders","purpose":"jobs","lease":0}`, &pool)
	var join struct {
		Token string `json:"token"`
	}
	startupCreate(t, f, "runner-pools/"+pool.ID+"/join-tokens", "", &join)
	runner := newFlowRunner(t, f.srv.Handler(), now)
	runner.token = join.Token
	runner.join(pool.ID)
	return runner
}

func queueStartupPlan(t *testing.T, f fixture, name string) string {
	t.Helper()

	code, _ := tofuDoPath(t, f, http.MethodPost, "/api/v2/organizations/acme/workspaces",
		`{"data":{"type":"workspaces","attributes":{"name":"`+name+`"}}}`)
	if code != http.StatusCreated {
		t.Fatalf("create workspace = %d, want 201", code)
	}
	var job struct {
		ID string `json:"id"`
	}
	startupCreate(t, f, "jobs", `{"unit":{"tool":"opentofu","name":"`+name+`"},"operation":"plan","pool":"builders",
 "location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"startup"}`, &job)
	return job.ID
}

func checkStartupJob(t *testing.T, f fixture, id, state string) {
	t.Helper()

	code, data := f.do(t, http.MethodGet, startupAPI+"jobs/"+id, adminToken, "")
	if code != http.StatusOK {
		t.Fatalf("get job = %d, want 200", code)
	}
	var job struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	decodeJSON(t, data, &job)
	if job.ID != id || job.State != state {
		t.Fatalf("job = %s %s, want %s %s", job.ID, job.State, id, state)
	}
}

func checkStartupInventory(t *testing.T, f fixture, webState string) {
	t.Helper()

	code, data := f.do(t, http.MethodGet, startupAPI+"units", adminToken, "")
	if code != http.StatusOK {
		t.Fatalf("inventory = %d, want 200", code)
	}
	type state struct {
		State string `json:"state"`
	}
	type unit struct {
		Reference string  `json:"reference"`
		States    []state `json:"states"`
	}
	var result struct {
		Units []unit `json:"units"`
	}
	decodeJSON(t, data, &result)
	if len(result.Units) != 2 {
		t.Fatalf("got %d workspaces, want 2", len(result.Units))
	}
	got := make(map[string]string)
	for _, u := range result.Units {
		got[u.Reference] = ""
		for _, s := range u.States {
			if s.State == "running" || s.State == "queued" || s.State == "awaiting-approval" {
				got[u.Reference] += s.State
			}
		}
	}
	want := map[string]string{"opentofu:acme/web": webState, "opentofu:acme/control": ""}
	if !maps.Equal(got, want) {
		t.Errorf("inventory job states = %v, want %v", got, want)
	}
}
