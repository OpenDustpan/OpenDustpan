package runnerapi_test

import (
	"context"
	"database/sql"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // Register the PostgreSQL driver for the lease update.

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const pastLeaseMS = 946684800000 // 2000-01-01 UTC.

// The stores use database time for leases. Simulate elapsed time by moving
// only the deadline of the exact claim that the first poll acquired.
func expireLease(t *testing.T, driver, source string, c durable.Claim) {
	t.Helper()
	db, err := sql.Open(driver, source)
	if err != nil {
		t.Fatal("open lease fixture")
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close lease fixture: %v", closeErr)
		}
	}()
	result, err := db.ExecContext(t.Context(), `UPDATE durable_operations SET claim_expires_at_ms = $1
		WHERE id = $2 AND state = 'running' AND claim_owner = $3 AND claim_token = $4
		AND claim_expires_at_ms = $5`, pastLeaseMS, string(c.Operation), c.Owner, c.Token, c.ExpiresAt.UnixMilli())
	if err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		t.Fatalf("expire lease = %d rows, %v, want 1", n, err)
	}
}

func TestRunnerFailoverInventory(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			runnerFailoverInventory(t, b)
		})
	}
}

func runnerFailoverInventory(t *testing.T, b backend) {
	t.Helper()
	log := newTestAudit()
	// The store compares the time of each proof with its own clock, so the clock
	// of the test starts 5 minutes ahead. It stands still while the store goes on.
	clock := &fakeClock{mu: sync.Mutex{}, at: fresh(t).at.Add(5 * time.Minute).UTC().Truncate(time.Millisecond)}
	e := newEnvServing(t, b.open, func(s stores, o *serveOptions) {
		o.now = clock.Now
		o.claimer = job.NewClaimer(
			s.jobs,
			s.operations,
			s.namespaces,
			jobtest.NoGates{}, job.WithRevisionCheck(testRevisions{}),
			job.WithClaimerClock(clock.Now),
		)
		o.jobs = s.jobs
		o.mutate = func(cfg *runnerapi.Config) { cfg.Audit = log }
	})
	e.clock.base = clock.Now
	reader, ok := e.store.units.(inventory.Reader)
	if !ok {
		t.Fatal("store has no inventory reader")
	}
	pool := e.createPool()
	first, second := e.newRunner("builder-1"), e.newRunner("builder-2")
	for _, r := range []*fakeRunner{first, second} {
		if status, _ := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
			t.Fatalf("join = %d, want 200", status)
		}
	}
	unit := unitOf(t, e.store, e.fence, "network")
	check := func(states ...inventory.StateSince) {
		t.Helper()
		checkPlanInventory(t, reader, e.fence.Namespace, unit.UnitID(), states...)
	}
	j := dispatchPlan(t, e, pool, unit)
	requirePendingPlan(t, e, &j)
	check()

	clock.Advance(time.Second)
	one := pollPlan(t, first, pool, &j, 1)
	stale := one.launch()
	running, op := runningPlan(t, one)
	since := inventory.StateSince{State: inventory.StateRunning, Since: running.StateChangedAt}
	check(since)

	bumpPlanFence(t, e, &running)
	unchangedPlan(t, one, &running, op)
	check(since)
	if second.poll(0) != nil {
		t.Fatal("second runner got work before lease expiry")
	}
	unchangedPlan(t, one, &running, op)
	check(since)

	e.store.expireClaim(op.Claim)
	op.Claim.ExpiresAt = time.UnixMilli(pastLeaseMS).UTC()
	unchangedPlan(t, one, &running, op)
	check()

	clock.Advance(time.Second)
	two := pollPlan(t, second, pool, &j, 2)
	current := two.launch()
	taken, live := runningPlan(t, two)
	if !taken.StateChangedAt.Equal(since.Since) {
		t.Fatal("takeover changed the running time")
	}
	check(since)

	finish := protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil}
	stale.expect(
		t,
		"stale finish",
		stale.post(protocol.PathSessionFinish, finish),
		http.StatusConflict,
		protocol.ErrorClaimLost,
	)
	requireSessionRefusal(t, log, "session-expired")
	entries := log.entriesOf(sessionRefusedAction)
	wantReason := "session check refused: reason session-expired on POST " + protocol.PathSessionFinish
	if len(entries) != 1 || entries[0].Reason != wantReason {
		t.Fatal("unexpected refusal reason or route")
	}
	unchangedPlan(t, two, &taken, live)
	check(since)

	// The step records of the replaced claim do not count, and there are none.
	current.expect(t, "finish with no step", current.post(protocol.PathSessionFinish, finish), http.StatusBadRequest,
		protocol.ErrorInvalid)
	unchangedPlan(t, two, &taken, live)
	endPlanStep(t, two, live.Claim)
	current.expect(t, "finish", current.post(protocol.PathSessionFinish, finish), http.StatusNoContent, "")
	requireFinishedPlan(t, two)
	check()
}

func requirePendingPlan(t *testing.T, e *env, j *job.Job) {
	t.Helper()
	var empty durable.Claim
	if j.State != job.StateDispatched || j.Phases[0].Claims != 0 {
		t.Fatalf("initial job = %s, want dispatched", j.State)
	}
	pending, err := e.store.operations.Get(t.Context(), durable.ID(j.Phases[0].Operation))
	if err != nil || pending.State != durable.StatePending || pending.Claim != empty {
		t.Fatalf("initial operation = %s, %v, want pending without a claim", pending.State, err)
	}
}

func requireFinishedPlan(t *testing.T, two *sessionEnv) {
	t.Helper()
	var empty durable.Claim
	done, err := two.store.jobs.Get(t.Context(), job.ID(two.work.Job))
	if err != nil || done.State != job.StateSucceeded ||
		done.Phases[0].Executor != two.runner.id || done.Phases[0].Claims != 2 {
		t.Fatalf("job = %s, %v, want success by second runner", done.State, err)
	}
	if end := two.opState(); end.State != durable.StateSucceeded || end.Claim != empty {
		t.Fatalf("operation = %s, want success without a claim", end.State)
	}
}

func pollPlan(t *testing.T, r *fakeRunner, pool string, j *job.Job, attempt int64) *sessionEnv {
	t.Helper()
	w := r.poll(0)
	if w == nil || w.Job != string(j.ID) || w.Phase != 0 ||
		w.Operation != j.Phases[0].Operation || w.Token != attempt {
		t.Fatalf("poll did not return phase 0 of %s with claim %d", j.ID, attempt)
	}
	return &sessionEnv{env: r.e, jobs: nil, claimer: nil, logs: nil, pool: pool, runner: r, work: w}
}

func runningPlan(t *testing.T, s *sessionEnv) (job.Job, durable.Operation) {
	t.Helper()
	j, err := s.store.jobs.Get(t.Context(), job.ID(s.work.Job))
	if err != nil || j.State != job.StateRunning || j.StateChangedAt.IsZero() ||
		j.Phases[0].Executor != s.runner.id || int64(j.Phases[0].Claims) != s.work.Token {
		t.Fatalf("job = %s, %v, want running under %s", j.State, err, s.runner.id)
	}
	op := s.opState()
	if op.State != durable.StateRunning || op.Claim.Owner != s.runner.id || op.Claim.Token != s.work.Token ||
		string(op.Claim.Operation) != s.work.Operation || !op.Claim.ExpiresAt.Equal(s.work.ExpiresAt) {
		t.Fatal("operation does not hold the polled claim")
	}
	return j, op
}

func unchangedPlan(t *testing.T, s *sessionEnv, want *job.Job, op durable.Operation) {
	t.Helper()
	got, err := s.store.jobs.Get(t.Context(), want.ID)
	if err != nil || !reflect.DeepEqual(got, *want) {
		t.Fatalf("job changed or read failed: %v", err)
	}
	if !reflect.DeepEqual(s.opState(), op) {
		t.Fatal("operation changed unexpectedly")
	}
}

func bumpPlanFence(t *testing.T, e *env, j *job.Job) {
	t.Helper()
	store, ok := e.store.units.(interface {
		BumpFailoverVersions(ctx context.Context) (int64, error)
	})
	if !ok {
		t.Fatal("store cannot bump namespace fences")
	}
	n, err := store.BumpFailoverVersions(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("bump = %d, %v, want one namespace", n, err)
	}
	ns, err := e.store.namespaces.GetNamespace(t.Context(), e.fence.Namespace)
	if err != nil || ns.ID != j.NamespaceID || ns.FailoverVersion != e.fence.FailoverVersion+1 {
		t.Fatalf("namespace fence did not advance for the job: %v", err)
	}
}
