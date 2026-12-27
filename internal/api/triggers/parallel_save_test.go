package triggers_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/triggers"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type saveDatabase interface {
	namespace.Store
	inventory.Reader
	stack.Store
	audit.Store
	Triggers() trigger.Store
}

// Hold both POSTs after authorization and the pool check, before either
// transaction starts. A handler that exits early must release its peer too.
type pairedWrites struct {
	trigger.Store

	calls atomic.Int32
	ready chan struct{}
}

func (p *pairedWrites) PutWithPool(ctx context.Context, tr trigger.Trigger, f namespace.Fence, e audit.Entry) error {
	if p.calls.Add(1) == 2 {
		close(p.ready)
	}
	select {
	case <-p.ready:
		return p.Store.PutWithPool(ctx, tr, f, e)
	case <-ctx.Done():
		return fmt.Errorf("wait for both saves: %w", ctx.Err())
	}
}

// TestTriggerRoutesParallelSave lets either POST win. The other must name
// the loop without committing a second trigger or audit entry.
func TestTriggerRoutesParallelSave(t *testing.T) {
	t.Parallel()
	t.Run("SQLite", func(t *testing.T) {
		t.Parallel()
		db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if closeErr := db.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		})
		checkParallelSave(t, db, db.TriggerLimits(), db.Runners())
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		t.Parallel()
		base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
		}
		// No migrated template in this package. Open migrates a fresh clone.
		u, err := url.Parse(pgtest.MigratedURLWithTimeout(t, base, "template0", time.Minute))
		if err != nil {
			t.Fatal("invalid clone URL")
		}
		q := u.Query()
		q.Set("search_path", "public")
		u.RawQuery = q.Encode()
		db, err := postgres.Open(t.Context(), u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		checkParallelSave(t, db, db.TriggerLimits(), db.Runners())
	})
}

func saveStack(t *testing.T, db saveDatabase, ns namespace.Namespace, name string) unitRef {
	t.Helper()
	ref, err := stack.ParseRef(ns.Name.String(), "project", name)
	if err != nil {
		t.Fatal(err)
	}
	st := stack.Stack{
		NamespaceID: ns.ID,
		CreatedAt:   ns.CreatedAt,
		UpdatedAt:   ns.CreatedAt,
		Tags:        map[string]string{},
		Ref:         ref,
		ID:          stack.ID("stk-" + name),
		Version:     0,
	}
	if err = db.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	return unitRef{ID: st.ID.String(), Tool: "Pulumi", Name: "project/" + name}
}

func (p *pairedWrites) handler(
	t *testing.T,
	db saveDatabase,
	limits trigger.LimitReader,
	pools runner.PoolStore,
	units [2]unitRef,
) *rig {
	t.Helper()
	holds := make([]string, 1, 1+3*len(units))
	holds[0] = "namespace:read acme"
	for _, u := range units {
		for _, action := range []string{"unit:read", "unit:manage", "unit:run-plan"} {
			holds = append(holds, action+" pulumi:acme/"+u.Name)
		}
	}
	r := newRig(t, newAuthorizer(holds...))
	cfg := rigConfig(r, r.parts)
	cfg.Units, cfg.Store, cfg.Limits = db, p, limits
	cfg.Audit, cfg.DenialLimiter = db, writingLimiter()
	var err error
	cfg.Namespaces, err = namespace.NewService(namespace.Config{Store: db, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Manager, err = trigger.NewManager(trigger.ManagerConfig{
		Pools:      pools,
		Records:    nil,
		Tokens:     nil,
		Store:      p,
		Dispatcher: r.disp,
		Authorizer: cfg.Authorizer,
		Savers:     r.savers,
		Units:      unitsPort{inv: db},
		Fences:     fences{},
		Limits:     limits,
		Now:        func() time.Time { return time.Unix(1_800_000_000, 0) },
		NewID:      nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.h, err = triggers.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func savePath(u unitRef) string { return "/api/dustpan/v1/namespaces/acme/units/" + u.ID + "/triggers" }

func checkParallelSave(t *testing.T, db saveDatabase, limits trigger.LimitReader, pools runner.PoolStore) {
	t.Helper()
	ns, err := (fakeNamespaces{}).GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	var pool runner.Pool
	pool.Name, pool.Namespace, pool.Purpose = "ci", ns.Name, runner.PurposeJobs
	pool.CreatedAt, pool.UpdatedAt = ns.CreatedAt, ns.CreatedAt
	if _, err = pools.CreatePool(t.Context(), pool, ns.Fence(), nil); err != nil {
		t.Fatal(err)
	}
	units := [2]unitRef{saveStack(t, db, ns, "net"), saveStack(t, db, ns, "app")}
	writes := &pairedWrites{Store: db.Triggers(), calls: atomic.Int32{}, ready: make(chan struct{})}
	r := writes.handler(t, db, limits, pools, units)
	before := serverSequence(t, db)
	var responses [2]*httptest.ResponseRecorder
	var group sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for i, u := range units {
		group.Go(func() {
			req := httptest.NewRequestWithContext(
				ctx,
				http.MethodPost,
				savePath(u),
				strings.NewReader(`{"kind":"follows","source":{"id":"`+units[1-i].ID+`"}}`),
			)
			req.Header.Set("Authorization", "token "+testToken)
			responses[i] = httptest.NewRecorder()
			r.h.ServeHTTP(responses[i], req)
			if writes.calls.Load() < 2 {
				cancel()
			}
		})
	}
	group.Wait()
	winner := 0
	if responses[1].Code == http.StatusCreated {
		winner = 1
	}
	ok, conflict := responses[winner], responses[1-winner]
	if writes.calls.Load() != 2 || ok.Code != http.StatusCreated || conflict.Code != http.StatusConflict {
		t.Fatalf(
			"Put calls = %d, responses = %d %s and %d %s",
			writes.calls.Load(),
			ok.Code,
			ok.Body,
			conflict.Code,
			conflict.Body,
		)
	}
	unit, source := units[winner], units[1-winner]
	id := checkSaveResponses(t, ok, conflict, unit, source)
	checkSavedGraph(t, db, unit, source, id)
	if serverSequence(t, db) != before {
		t.Error("save wrote a server audit entry")
	}
	if r.disp.fires() != 0 {
		t.Error("save dispatched a job")
	}
}

func checkSaveResponses(t *testing.T, ok, conflict *httptest.ResponseRecorder, unit, source unitRef) string {
	t.Helper()
	got := decode[answer](t, ok.Body.String())
	ref := func(u unitRef) string { return fmt.Sprintf(`{"id":%q,"tool":"Pulumi","name":%q}`, u.ID, u.Name) }
	target, upstream := ref(unit), ref(source)
	created := fmt.Sprintf(`{"id":%q,"namespace":"acme","unit":%s,"kind":"follows","source":%s,`+
		`"enabled":true,"lastSaver":%q,"needsNewSave":false}`+"\n", got.ID, target, upstream, ada)
	if got.ID == "" || ok.Body.String() != created || ok.Header().Get("Location") != savePath(unit)+"/"+got.ID {
		t.Errorf("created = %s, want %s", ok.Body, created)
	}
	// The refused edge starts at the winning target. Both stacks are readable.
	cycle := fmt.Sprintf(`{"message":"trigger closes a loop of units: %s -\u003e %s -\u003e %s",`+
		`"code":409,"errorCode":"trigger.cycle","units":[%s,%s,%s]}`+"\n", unit.Name, source.Name, unit.Name, target, upstream, target)
	header := conflict.Header()
	if conflict.Body.String() != cycle || header.Get("Location") != "" ||
		header.Get("Content-Type") != "application/json" || header.Get("Cache-Control") != "no-store" {
		t.Errorf("refusal = %s, want %s", conflict.Body, cycle)
	}
	return got.ID
}

func checkSavedGraph(t *testing.T, db saveDatabase, unit, source unitRef, id string) {
	t.Helper()
	store := db.Triggers()
	target, upstream := graphUnit("pulumi", unit.ID), graphUnit("pulumi", source.ID)
	rows, err := store.List(t.Context(), target)
	if err != nil || len(rows) != 1 {
		t.Fatalf("saved rows = %d, err = %v", len(rows), err)
	}
	want := trigger.Trigger{
		ID: trigger.ID(id), Unit: target, Source: upstream, Enabled: true, Kind: trigger.KindFollows,
		Frequency: trigger.Frequency{Preset: "", Cron: ""}, LastSaver: ada, LastSaverID: "prn-" + ada, RunAsID: "",
		Paths: trigger.StoredPaths(""),
	}
	if rows[0] != want {
		t.Errorf("saved row = %+v, want %+v", rows[0], want)
	}
	followers, err := store.Followers(t.Context(), upstream)
	if err != nil || len(followers) != 1 || followers[0] != want {
		t.Error("expected only the winning follower")
	}
	reverse, err := store.List(t.Context(), upstream)
	if err != nil || len(reverse) != 0 {
		t.Error("expected no reverse trigger")
	}
	checkSaveAudit(t, db, unit, source, id)
}

func checkSaveAudit(t *testing.T, db audit.Store, unit, source unitRef, id string) {
	t.Helper()
	page, err := db.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || page.More || len(page.Entries) != 1 {
		t.Fatalf("audit count = %d, err = %v", len(page.Entries), err)
	}
	e := &page.Entries[0]
	if e.Namespace != "acme" || e.ObjectID != unit.ID || e.Subject != ada ||
		e.Kind != audit.KindChange ||
		e.Outcome != audit.OutcomeSuccess || e.Action != string(trigger.SettingsAction) || e.Reason != "save trigger" ||
		e.Channel != audit.ChannelAPI {
		t.Error("wrong audit scope or action")
	}
	checkSaveChanges(t, e, unit, source, id)
}

// The installation can already have server entries before either POST.
func serverSequence(t *testing.T, db audit.Store) int64 {
	t.Helper()
	page, err := db.List(t.Context(), audit.ServerScope, audit.Page{Size: 1, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) == 0 {
		return 0
	}
	return page.Entries[0].Sequence
}

func checkSaveChanges(t *testing.T, e *audit.Entry, unit, source unitRef, id string) {
	t.Helper()
	changes := map[string]string{}
	for _, c := range e.Changes {
		changes[c.Key] = c.New
	}
	want := map[string]string{"trigger": id, "kind": "follows", "enabled": "true", "source": source.ID}
	if e.Object != "pulumi:acme/"+unit.Name || e.TokenID != "tok-1" || len(e.Changes) != len(want) ||
		!maps.Equal(changes, want) {
		t.Error("expected one change for the winning save")
	}
}
