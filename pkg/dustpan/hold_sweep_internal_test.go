package dustpan

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Leave two holds without a readable job or owning operation, plus one
// orphan that sorts first and must never be opened by name.
func heldUnits(t *testing.T) (*Server, *sql.DB) {
	t.Helper()

	ctx := t.Context()
	path := sqlitetest.Path(t)
	st, err := OpenStore(ctx, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	// Create the namespace through the server to install its ordinary
	// housekeeping grants. No extra grant should be needed by the sweep.
	srv := itemKeyCleanupServer(t, st, t.TempDir())
	if srv.holdSweep == nil {
		t.Fatal("missing change hold sweep")
	}

	ns := createNamespaceOverHTTP(t, srv, st, "acme")
	units, ok := st.StorePorts.(checkerStore)
	if !ok {
		t.Fatalf("missing unit store on %T", st.StorePorts)
	}

	seedUnit(t, units, ns, stack.InventoryTool, "web/prod")
	seedUnit(t, units, ns, workspace.InventoryTool, "prod")

	db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	_, err = db.ExecContext(ctx, `INSERT INTO change_holds
 (unit_id,cause,job_id,phase,namespace_id,tool,operation_id,claim_token,started_at_ms)
 SELECT i.unit_id,'end-not-confirmed','job-' || i.tool,0,n.id,i.tool,'lost',1,1
 FROM inventory i JOIN namespaces n ON n.name = i.namespace WHERE n.name='acme'
 UNION ALL SELECT '000-gone','end-not-confirmed','job-gone',0,id,'pulumi','lost',1,1
 FROM namespaces WHERE name='acme'`)
	if err != nil {
		t.Fatal(err)
	}

	return srv, db
}

func checkOpened(t *testing.T, db *sql.DB, want int) {
	t.Helper()

	var live, orphan int

	err := db.QueryRowContext(t.Context(), `SELECT count(*),count(CASE WHEN job_id='job-gone' THEN 1 END)
 FROM change_holds WHERE opened_at_ms IS NOT NULL`).Scan(&live, &orphan)
	if err != nil {
		t.Fatal(err)
	}

	if live != want || orphan != 0 {
		t.Fatalf("opened %d including %d orphans, want %d live units only", live, orphan, want)
	}
}

func TestJobScheduleChangeHoldRuns(t *testing.T) {
	t.Parallel()
	live, db := heldUnits(t)
	// Run just the registered hold schedule, with a one-row page.
	srv := testServer(live.durable, "a")
	srv.holdSweep = live.holdSweep
	srv.holdSweep.pageSize = 1

	var found *durable.ScheduleSpec
	for _, spec := range srv.jobSchedules() {
		if spec.Name == "change-hold.open" {
			found = &spec
		}
	}

	if found == nil || found.Kind != kindHoldSweep || found.Version != jobScheduleVersion ||
		found.Interval != time.Minute {
		t.Fatalf("change hold schedule = %+v", found)
	}

	pair := newPair(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	wg.Go(func() { pair.Sched.Run(ctx) })
	wg.Go(func() { pair.Run.Run(ctx) })
	waitForRuns(t, srv, kindHoldSweep, 1)
	cancel()
	wg.Wait()

	for _, op := range listOps(t, srv, kindHoldSweep) {
		if op.State != durable.StateSucceeded {
			t.Fatalf("hold sweep %s = %s", op.ID, op.State)
		}
	}

	checkOpened(t, db, 2)
}

func TestChangeHoldSweepRequiresGrant(t *testing.T) {
	t.Parallel()
	srv, db := heldUnits(t)
	grants := housekeepingtest.NewGrants()
	h := srv.holdSweep
	h.auth = grants
	h.pageSize = 1
	if err := h.run(t.Context()); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("missing grant: %v", err)
	}
	if grants.Asked() != 2 {
		t.Fatalf("asked for %d units, want both live units", grants.Asked())
	}

	checkOpened(t, db, 0)

	cfg := defaultSettings()
	cfg.inventoryReader = h.units
	cfg.durableStore = srv.durable
	cfg.authorizer = grants
	cfg.namespaceStore = h.namespaces
	cfg.jobStore = struct{ job.Store }{Store: nil}
	if newHoldSweep(cfg) != nil {
		t.Fatal("scheduled without a hold store")
	}
}
