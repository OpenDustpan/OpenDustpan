package dustpan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/accesstoken/accesstokentest"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// scheduleTestEvery is the tick of the schedule tests: short enough for a
// fast test, long enough for the store clock to tell ticks apart.
const scheduleTestEvery = 50 * time.Millisecond

// scheduleTestDeadline is how long each schedule test waits for two runs.
const scheduleTestDeadline = 10 * time.Second

// durableRunnerPair holds the scheduler and the runner of one instance.
type durableRunnerPair struct {
	Sched *durable.Scheduler
	Run   *durable.Runner
}

// newPair builds the scheduler and the runner of srv.
func newPair(t *testing.T, srv *Server) durableRunnerPair {
	t.Helper()

	sched, runner, err := srv.newJobRunner()
	if err != nil {
		t.Fatalf("job runner: %v", err)
	}

	if sched == nil || runner == nil {
		t.Fatal("job runner is nil with jobs enabled")
	}

	return durableRunnerPair{Sched: sched, Run: runner}
}

// listOps returns the operations of kind that the store holds.
func listOps(t *testing.T, srv *Server, kind durable.Kind) []durable.Operation {
	t.Helper()

	ops, err := srv.durable.List(t.Context(), durable.Filter{Kind: kind, States: nil, Limit: 0})
	if err != nil {
		t.Fatalf("list operations of %s: %v", kind, err)
	}

	return ops
}

// waitForTwoRuns polls until at least two operations of kind reached a
// terminal state, or fails after scheduleTestDeadline. Ticks collapse when
// no instance runs them, so the count is load dependent: two ended runs
// prove progress without a fixed window. Ended runs also prove the job body
// ran, not only that the tick was claimed.
func waitForTwoRuns(t *testing.T, srv *Server, kind durable.Kind) {
	t.Helper()

	waitForRuns(t, srv, kind, 2)
}

// waitForRuns polls until at least want operations of kind reached a terminal
// state, or fails after scheduleTestDeadline.
func waitForRuns(t *testing.T, srv *Server, kind durable.Kind, want int) {
	t.Helper()

	deadline := time.Now().Add(scheduleTestDeadline)

	for {
		ops := listOps(t, srv, kind)
		ended := 0

		for i := range ops {
			if ops[i].State.Terminal() {
				ended++
			}
		}

		if ended >= want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("ended operations of %s = %d, want at least %d", kind, ended, want)
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("test context done while waiting for two runs of %s: %v", kind, t.Context().Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// checkTickKeysOnce fails when two operations of kind share one tick key.
// Each operation key is the tick key of its tick, so a duplicate key means
// one tick ran twice. Unique keys bound the runs above without a fixed
// window.
func checkTickKeysOnce(t *testing.T, srv *Server, kind durable.Kind) {
	t.Helper()

	ops := listOps(t, srv, kind)

	if len(ops) < 2 {
		t.Fatalf("operations of %s = %d, want at least 2: two runs prove progress", kind, len(ops))
	}

	seen := make(map[string]struct{}, len(ops))

	for i := range ops {
		key := ops[i].Key
		if key == "" {
			t.Fatalf("operation of %s has an empty key: each run records its tick key", kind)
		}

		if _, dup := seen[key]; dup {
			t.Fatalf("tick key %q of %s ran twice: one instance runs each tick", key, kind)
		}

		seen[key] = struct{}{}
	}
}

// testServer returns a Server with only the fields that the job tests use.
func testServer(durableStore DurableStore, owner string) *Server {
	return &Server{
		agreement: agreementStart{
			store: nil, audit: nil, signer: nil, tokens: nil, compared: nil, budgetKiB: 0,
		},
		notifyDispatcher:  nil,
		writeBackExecutor: nil,
		profilePurger:     noProfilePurger(),
		sourceFetches:     nil,
		sourceSweeper:     nil,
		lockWatch:         nil,
		tokenWarnings:     nil,
		lastAdminWarnings: nil,
		sessionKeys:       nil,
		ipLock:            ipAllowlistLockStart{settings: nil, audit: nil, namespaces: nil},
		tlsPolicy:         tlspolicy.Policy{},
		claimSweeper:      nil,
		grantExpiry:       nil,
		historyExpiry:     nil,
		kind:              kindState{store: nil, principals: nil, kind: ""},
		instances:         instanceState{store: nil, id: "", version: "", named: false, registered: nil},
		ready:             nil,
		polls:             nil,
		drainPeriod:       0,
		tempAdmins:        nil,
		manualLocks:       nil,
		reconciler:        nil,
		artifactSweeper:   nil,
		writeBackCleaner:  nil,
		writeBackReviews:  nil, reviewEnded: nil, supersededSweeper: nil,
		storedSettings:       storedSettingsStart{settings: nil, lockoutAllowed: false},
		itemKeyCleaner:       nil,
		nameLocks:            noNameLocks(),
		recordPrune:          nil,
		recordPruneEvery:     0,
		profileSessions:      nil,
		profileSessionsEvery: 0,
		issuer:               nil,
		handler:              nil,
		closeBuiltin:         nil,
		started:              nil,
		ungated:              nil,
		mounted:              nil,
		root:                 nil,
		logger:               slog.New(slog.DiscardHandler),
		listenAddr:           "",
		listener:             nil,
		secrets:              nil,
		secretKeys:           nil,
		secretWrapper:        nil,
		agentKeys:            nil,
		workspaces:           nil,
		backups:              nil,
		restores:             nil,
		storeChecks:          nil,
		now:                  nil,
		registry:             nil,
		tlsCertFile:          "",
		tlsKeyFile:           "",
		observed:             nil,
		chain:                nil,
		tokens:               nil,
		shipper:              nil,
		beforeServe:          nil,
		deleted:              nil,
		signInRequests:       nil,
		usedTickets:          nil,
		signInPruneEvery:     0,
		signInProviders:      providerBinding{store: nil, binds: nil, providers: nil},
		durable:              durableStore,
		durableOwner:         owner,
		inactivityEvery:      scheduleTestEvery,
		deletedEvery:         scheduleTestEvery,
		idempotency:          nil,
		idempotencyEvery:     0,
		auditChainEvery:      0,
		components:           AllComponents(),
		watch:                nil,
		flushDenials:         nil,
		stateWrite: stateWriteStart{
			effective: stategate.Effective{Mode: "", Reason: "", Checked: nil, Unchecked: nil},
			audit:     nil,
		},
		signInPath: signInPathStart{
			path: signinpath.Rule{}, static: setting.StaticValue{Source: "", Value: "", By: ""}, reader: nil,
			audit: nil, api: false,
		},
	}
}

// waitForPurge polls until every unit of units has no blob left, or fails
// after 10 seconds. The sweep purges every due unit in each run, so two
// ended runs prove progress but not that an in-flight run finished its
// page: teardown must wait for the blobs, not only for the runs.
func waitForPurge(t *testing.T, f sweepFixture, units []sweptUnit) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		pendingID := ""
		pendingN := 0

		for _, u := range units {
			if n := f.blobCount(t, u.prefix); n != 0 {
				pendingID, pendingN = u.id, n

				break
			}
		}

		if pendingID == "" {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("blobs of %s = %d, want 0 after 10 seconds: the sweep purged the unit", pendingID, pendingN)
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("test context done while waiting for the purge of %s: %v", pendingID, t.Context().Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// TestJobSchedulesRunDeletedSweepOncePerTick proves that two instances on one
// store purge each deleted unit once per tick: the store holds about one
// operation per tick, not two, and the units are gone. The intervals are
// short for the test; the production intervals stay one hour.
func TestJobSchedulesRunDeletedSweepOncePerTick(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	units := f.deleteUnits(t)
	f.clock.advance(2 * time.Hour)

	a := testServer(f.store.DurableOperations(), "a")
	a.deleted, a.observed = f.sweeper, f.observed
	a.deletedEvery = scheduleTestEvery

	b := testServer(f.store.DurableOperations(), "b")
	b.deleted, b.observed = f.sweeper, f.observed
	b.deletedEvery = scheduleTestEvery

	aPair, bPair := newPair(t, a), newPair(t, b)

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	for _, r := range []func(context.Context){aPair.Sched.Run, aPair.Run.Run, bPair.Sched.Run, bPair.Run.Run} {
		wg.Go(func() { r(ctx) })
	}

	waitForTwoRuns(t, a, kindDeleted)
	waitForPurge(t, f, units)
	cancel()
	wg.Wait()

	checkTickKeysOnce(t, a, kindDeleted)
}

// TestJobSchedulesRunSignInPruneOncePerTick proves that two instances on one
// store prune the expired sign-in requests once per tick. The intervals are
// short for the test; the production interval stays one request lifetime.
func TestJobSchedulesRunSignInPruneOncePerTick(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: st, Providers: nil, Inactivity: nil, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	for range 2 {
		state, stateErr := session.NewSecret()
		if stateErr != nil {
			t.Fatalf("state: %v", stateErr)
		}

		begin := session.Begin{
			State: state, Method: session.MethodOIDC, Provider: "corp", Nonce: "n-0S6_WzA2Mj-rG7k3QpL",
			Verifier: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", ReturnPath: "/", MaxAge: 0, HasMaxAge: false,
		}
		if beginErr := sessions.BeginRequest(t.Context(), begin); beginErr != nil {
			t.Fatalf("begin: %v", beginErr)
		}
	}

	a := testServer(st.DurableOperations(), "a")
	a.signInRequests, a.signInPruneEvery = sessions, scheduleTestEvery

	b := testServer(st.DurableOperations(), "b")
	b.signInRequests, b.signInPruneEvery = sessions, scheduleTestEvery

	aPair, bPair := newPair(t, a), newPair(t, b)

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	for _, r := range []func(context.Context){aPair.Sched.Run, aPair.Run.Run, bPair.Sched.Run, bPair.Run.Run} {
		wg.Go(func() { r(ctx) })
	}

	waitForTwoRuns(t, a, kindSignInPrune)
	cancel()
	wg.Wait()

	checkTickKeysOnce(t, a, kindSignInPrune)
}

// TestJobSchedulesRunInactivityDisableOncePerTick proves that two instances on
// one store run the inactivity disable once per tick. The intervals are short
// for the test; the production interval stays one hour.
func TestJobSchedulesRunInactivityDisableOncePerTick(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	tokens, err := accesstoken.NewService(accesstoken.Config{
		Makers:     nil,
		TempAdmins: nil,
		Store:      st, Principals: st, Audit: st, Guard: noFreshStepGuard(t), Authorizer: nil,
		Reach: access.ReachConfig{
			Grants:      nil,
			Roles:       nil,
			Callers:     nil,
			Principals:  nil,
			Collections: nil,
			Units:       nil,
			Settings:    access.FixedSettings(true),
			Now:         nil,
		},
		Logger: slog.New(slog.DiscardHandler), Now: time.Now, NewID: nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	observed := metrics.NewServerMetrics("test", time.Now())

	a := testServer(st.DurableOperations(), "a")
	a.tokens, a.observed = tokens, observed
	a.inactivityEvery = scheduleTestEvery

	b := testServer(st.DurableOperations(), "b")
	b.tokens, b.observed = tokens, observed
	b.inactivityEvery = scheduleTestEvery

	aPair, bPair := newPair(t, a), newPair(t, b)

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	for _, r := range []func(context.Context){aPair.Sched.Run, aPair.Run.Run, bPair.Sched.Run, bPair.Run.Run} {
		wg.Go(func() { r(ctx) })
	}

	waitForTwoRuns(t, a, kindInactivity)
	cancel()
	wg.Wait()

	checkTickKeysOnce(t, a, kindInactivity)
}

// firstSchedule returns the first job schedule of s.
func firstSchedule(t *testing.T, s *Server) durable.ScheduleSpec {
	t.Helper()

	specs := s.jobSchedules()
	if len(specs) == 0 {
		t.Fatal("the server has no schedule")
	}

	return specs[0]
}

// TestStartRecordsAChangedInterval proves that no start changes the interval
// of a schedule in silence, for a process with the worker component and for a
// process with only the api component: each one logs the warning, and the
// installation log holds one entry with the instance for each change.
func TestStartRecordsAChangedInterval(t *testing.T) {
	t.Parallel()

	st := openTestStore(t)

	const stored = 7 * time.Hour

	worker, api := testServer(st.DurableOperations(), "ins-worker"), testServer(st.DurableOperations(), "ins-api")
	worker.tokens, worker.inactivityEvery = new(accesstoken.Service), time.Second
	worker.observed = metrics.NewServerMetrics("test", time.Now())
	api.tokens, api.inactivityEvery = new(accesstoken.Service), stored
	api.components = Components{api: true, worker: false}

	spec := firstSchedule(t, worker)
	spec.Interval = stored

	if _, err := st.DurableOperations().EnsureSchedule(t.Context(), spec, "ins-old"); err != nil {
		t.Fatalf("ensure the schedule of the old version: %v", err)
	}

	workerLog := &lockedLog{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	apiLog := &lockedLog{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	worker.logger = slog.New(slog.NewTextHandler(workerLog, nil))
	api.logger = slog.New(slog.NewTextHandler(apiLog, nil))

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	pair := newPair(t, worker)
	wg.Go(func() { pair.Sched.Run(ctx) })

	for !strings.Contains(workerLog.String(), "old_interval=7h0m0s new_interval=1s instance_id=ins-worker") {
		select {
		case <-ctx.Done():
			t.Fatalf("no warning from the worker:\n%s", workerLog)
		case <-time.After(10 * time.Millisecond):
		}
	}

	cancel()
	wg.Wait()

	if err := api.startBackground(t.Context(), &wg); err != nil {
		t.Fatalf("start the api component: %v", err)
	}

	if !strings.Contains(apiLog.String(), "old_interval=1s new_interval=7h0m0s instance_id=ins-api") {
		t.Errorf("no warning from the api component:\n%s", apiLog)
	}

	page, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	var subjects []string

	for _, e := range page.Entries {
		if e.Action == audit.ActionChangeScheduleInterval && e.Object == spec.Name {
			subjects = append(subjects, e.Subject)
		}
	}

	if !slices.Equal(subjects, []string{"ins-api", "ins-worker"}) {
		t.Errorf("subjects of the entries, newest first = %q, want ins-api and ins-worker", subjects)
	}
}

// TestJobScheduleReconcileRuns proves that a server with a reconciler lists the
// schedule job.reconcile with an interval of one minute and a runner kind, and
// that the first tick runs the reconcile to a successful end.
func TestJobScheduleReconcileRuns(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	reconciler, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil,
		Recheck: func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: true, Reason: "", PolicyVersion: "", Gates: nil}, nil
		},
		Store:           store.Jobs(),
		Principal:       housekeepingTestPrincipal(t, "job-reconcile"),
		Authorizer:      allowAllAuthorizer{},
		Namespaces:      store,
		QueueTimeout:    0,
		DispatchTimeout: 0,
		StateTimeout:    0,
		MaxPlanAge:      0,
		Approvers:       gate.ApproverPolicy{Production: true, IsDev: nil},
		FreshGuard:      freshstep.Guard{},
		Batch:           0,
		Now:             nil,
		Log:             nil,
		DecidePlan:      nil,
	})
	if err != nil {
		t.Fatalf("new reconciler: %v", err)
	}

	srv := testServer(store.DurableOperations(), "a")
	srv.reconciler = reconciler

	var found *durable.ScheduleSpec

	for _, spec := range srv.jobSchedules() {
		if spec.Name == job.ReconcileName {
			found = &spec
		}
	}

	if found == nil || found.Kind != job.KindReconcile || found.Interval != time.Minute {
		t.Fatalf("schedules = %+v, want %s every minute with kind %s", srv.jobSchedules(), job.ReconcileName,
			job.KindReconcile)
	}

	pair := newPair(t, srv)

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	wg.Go(func() { pair.Sched.Run(ctx) })
	wg.Go(func() { pair.Run.Run(ctx) })

	waitForRuns(t, srv, job.KindReconcile, 1)
	cancel()
	wg.Wait()

	for _, op := range listOps(t, srv, job.KindReconcile) {
		if op.State != durable.StateSucceeded {
			t.Fatalf("operation %s of the reconcile = %s, want succeeded", op.ID, op.State)
		}
	}
}

// newArtifactSweepServer returns a test server with the artifact sweep over a
// fresh SQLite store and an empty blob store.
func newArtifactSweepServer(t *testing.T) *Server {
	t.Helper()

	store, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	artifacts, err := job.NewArtifactBlobs(blobs, dropRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	sweeper, err := job.NewArtifactSweeper(job.ArtifactSweeperConfig{
		Jobs: store.Jobs(), Names: store.Jobs(), Blobs: artifacts, Namespaces: store, Guard: store,
		Clock: store, Operations: store.DurableOperations(), Audit: store,
		Principal: housekeepingTestPrincipal(t, "artifact-sweep"), Authorizer: allowAllAuthorizer{},
		Logger: nil, Now: nil, OnDeleteWait: nil,
	})
	if err != nil {
		t.Fatalf("new sweeper: %v", err)
	}

	srv := testServer(store.DurableOperations(), "a")
	srv.artifactSweeper = sweeper

	return srv
}

// runArtifactSweepStep runs the step of the kind of the artifact sweep of srv,
// and checks that its output is the result of a run that swept.
func runArtifactSweepStep(t *testing.T, srv *Server) {
	t.Helper()

	var kind *durable.KindSpec

	for _, k := range srv.jobKinds() {
		if k.Kind == job.KindArtifactSweep {
			kind = &k
		}
	}

	if kind == nil || len(kind.Steps) != 1 || kind.Version != job.ArtifactSweepVersion {
		t.Fatalf("kinds = %+v, want %s with one step", srv.jobKinds(), job.KindArtifactSweep)
	}

	// The step reads nothing of its context.
	var step durable.StepContext

	out, err := kind.Steps[0].Run(t.Context(), step)
	if err != nil {
		t.Fatalf("run the step of the artifact sweep: %v", err)
	}

	var res job.ArtifactSweepResult
	if decodeErr := json.Unmarshal(out, &res); decodeErr != nil || res.Skipped != "" || res.DeletedKeys == nil {
		t.Fatalf("step output = %s; want the result of a run that swept", out)
	}
}

// TestJobScheduleArtifactSweepRuns proves that a server with the artifact
// sweep lists the schedule job.artifact-sweep with an interval of one hour and
// a runner kind whose step runs the sweep to a successful end.
func TestJobScheduleArtifactSweepRuns(t *testing.T) {
	t.Parallel()

	srv := newArtifactSweepServer(t)

	var found *durable.ScheduleSpec

	for _, spec := range srv.jobSchedules() {
		if spec.Name == job.ArtifactSweepName {
			found = &spec
		}
	}

	if found == nil || found.Kind != job.KindArtifactSweep || found.Interval != time.Hour {
		t.Fatalf("schedules = %+v, want %s every hour with kind %s", srv.jobSchedules(), job.ArtifactSweepName,
			job.KindArtifactSweep)
	}

	// The interval is one hour, so the case runs the step of the kind itself
	// instead of waiting for a tick.
	runArtifactSweepStep(t, srv)
}

// TestJobScheduleSupersededSweepLists proves that a server with the update
// service lists the schedule stack.superseded-checkpoint-sweep with an
// interval of 15 minutes and a runner kind with one step.
func TestJobScheduleSupersededSweepLists(t *testing.T) {
	t.Parallel()

	srv := testServer(nil, "a")
	srv.supersededSweeper = &stack.Updates{}

	var found *durable.ScheduleSpec

	for _, spec := range srv.jobSchedules() {
		if spec.Name == stack.SupersededSweepName {
			found = &spec
		}
	}

	if found == nil || found.Kind != stack.KindSupersededSweep || found.Version != stack.SupersededSweepVersion ||
		found.Interval != 15*time.Minute {
		t.Fatalf("schedules = %+v, want %s every 15 minutes with kind %s", srv.jobSchedules(),
			stack.SupersededSweepName, stack.KindSupersededSweep)
	}

	var kind *durable.KindSpec

	for _, k := range srv.jobKinds() {
		if k.Kind == stack.KindSupersededSweep {
			kind = &k
		}
	}

	if kind == nil || len(kind.Steps) != 1 || kind.Version != stack.SupersededSweepVersion {
		t.Fatalf("kinds = %+v, want %s with one step", srv.jobKinds(), stack.KindSupersededSweep)
	}
}

// dropRefusals is a scopeaudit.Recorder that drops every refusal.
type dropRefusals struct{}

func (dropRefusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	return nil
}

// TestJobScheduleNameLockPruneRuns proves that a server whose store keeps
// the counts of the lockout by name lists the schedule name-lock-prune with
// the interval that the API shows, and a runner kind whose step runs one
// prune: its output is the result, and the store holds the entry of the run.
func TestJobScheduleNameLockPruneRuns(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	srv := testServer(store.DurableOperations(), "a")

	// The authorizer reads the stored grants of the store, as the server does.
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: store, Callers: store, Collections: nil, Units: store, Principals: store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	srv.nameLocks = nameLockPrune{
		locks: store, authz: authz, audit: store, principal: principal.Housekeeping(namedPurpose(t, "name-lock-prune")),
	}
	srv.now = time.Now

	var found *durable.ScheduleSpec

	for _, spec := range srv.jobSchedules() {
		if spec.Name == nameLockPruneScheduleName {
			found = &spec
		}
	}

	if found == nil || found.Kind != kindNameLockPrune || found.Interval != localusersvc.Prune().Interval {
		t.Fatalf("schedules = %+v, want %s every %s", srv.jobSchedules(), nameLockPruneScheduleName,
			localusersvc.Prune().Interval)
	}

	runNameLockPruneStep(t, srv)

	if runs := pruneEntries(t, store); runs != 1 {
		t.Fatalf("entries of the prune = %d, want 1", runs)
	}
}

// noNameLocks returns the prune of the name counts of a server that keeps no
// counts.
func noNameLocks() nameLockPrune {
	var none nameLockPrune

	return none
}

// namedPurpose returns the housekeeping purpose with the name.
func namedPurpose(t *testing.T, name string) principal.HousekeepingPurpose {
	t.Helper()

	p, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose %q", name)
	}

	return p
}

// runNameLockPruneStep runs the step of the kind of the prune of srv, and
// checks that its output is the result of a run.
func runNameLockPruneStep(t *testing.T, srv *Server) {
	t.Helper()

	var kind *durable.KindSpec

	for _, k := range srv.jobKinds() {
		if k.Kind == kindNameLockPrune {
			kind = &k
		}
	}

	if kind == nil || len(kind.Steps) != 1 {
		t.Fatalf("kinds = %+v, want %s with one step", srv.jobKinds(), kindNameLockPrune)
	}

	var step durable.StepContext

	out, err := kind.Steps[0].Run(t.Context(), step)
	if err != nil {
		t.Fatalf("run the step of the prune: %v", err)
	}

	var res localusersvc.PruneResult
	if decodeErr := json.Unmarshal(out, &res); decodeErr != nil || res.MaxRows != localusersvc.Prune().MaxRows {
		t.Fatalf("step output = %s; want the result of a run", out)
	}
}

// pruneEntries returns the count of the audit entries of the prune in store.
func pruneEntries(t *testing.T, store *sqlite.Store) int {
	t.Helper()

	page, err := store.List(t.Context(), audit.ServerScope, audit.Page{Size: 50, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	runs := 0

	for i := range page.Entries {
		if page.Entries[i].Action == localusersvc.ActionNameLocksPruned {
			runs++
		}
	}

	return runs
}

// TestJobSchedulesListDecisionRecordPrune proves that the decision record
// prune lists its schedule and its kind with a durable store and a store
// that keeps the records, and that the kind is not a duplicate.
func TestJobSchedulesListDecisionRecordPrune(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	createPruneNamespace(t, st, "acme")

	srv := testServer(st.DurableOperations(), "a")
	srv.recordPrune = newTestRecordPruner(st.Records(), st, &fakeRecordRetention{
		item: retentionItem("24"), err: nil, calls: 0,
	}, pruneNow, nil)

	schedules := 0

	for _, spec := range srv.jobSchedules() {
		if spec.Name != decisionRecordPruneScheduleName {
			continue
		}

		schedules++

		if spec.Kind != kindDecisionRecordPrune {
			t.Fatalf("schedule kind = %s, want %s", spec.Kind, kindDecisionRecordPrune)
		}

		if spec.Interval != decisionRecordPruneEvery {
			t.Fatalf("schedule interval = %v, want %v", spec.Interval, decisionRecordPruneEvery)
		}
	}

	if schedules != 1 {
		t.Fatalf("decision record prune schedules = %d, want 1", schedules)
	}

	kinds := 0

	for _, k := range srv.jobKinds() {
		if k.Kind == kindDecisionRecordPrune {
			kinds++
		}
	}

	if kinds != 1 {
		t.Fatalf("decision record prune kinds = %d, want 1", kinds)
	}
}

// TestNoDecisionRecordPruneWithoutGateStore proves that a server whose
// namespace store keeps no gates lists no prune schedule and no prune kind.
func TestNoDecisionRecordPruneWithoutGateStore(t *testing.T) {
	t.Parallel()

	without := testServer(nil, "a")

	for _, spec := range without.jobSchedules() {
		if spec.Name == decisionRecordPruneScheduleName {
			t.Fatalf("schedules without a gate store = %+v, want no %s",
				without.jobSchedules(), decisionRecordPruneScheduleName)
		}
	}

	for _, k := range without.jobKinds() {
		if k.Kind == kindDecisionRecordPrune {
			t.Fatalf("kinds without a gate store = %+v, want no %s", without.jobKinds(), kindDecisionRecordPrune)
		}
	}
}

// TestNoNameLockPruneWithoutCounts proves that a server whose store keeps no
// counts of the lockout by name lists no prune schedule and no prune kind.
func TestNoNameLockPruneWithoutCounts(t *testing.T) {
	t.Parallel()

	srv := testServer(nil, "a")

	for _, spec := range srv.jobSchedules() {
		if spec.Name == nameLockPruneScheduleName {
			t.Fatalf("schedules = %+v, want no %s", srv.jobSchedules(), nameLockPruneScheduleName)
		}
	}

	for _, k := range srv.jobKinds() {
		if k.Kind == kindNameLockPrune {
			t.Fatalf("kinds = %+v, want no %s", srv.jobKinds(), kindNameLockPrune)
		}
	}
}

// logRecordHandler is a slog.Handler that keeps the records that it handles.
type logRecordHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

// Enabled implements slog.Handler.
func (h *logRecordHandler) Enabled(context.Context, slog.Level) bool { return true }

// Handle implements slog.Handler.
func (h *logRecordHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.records = append(h.records, r.Clone())

	return nil
}

// WithAttrs implements slog.Handler.
func (h *logRecordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

// WithGroup implements slog.Handler.
func (h *logRecordHandler) WithGroup(string) slog.Handler { return h }

// all returns the records that the handler kept.
func (h *logRecordHandler) all() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]slog.Record(nil), h.records...)
}

// fakeSupersededSweeper answers the sweep with the result and the error of a
// test.
type fakeSupersededSweeper struct {
	res stack.SupersededSweepResult
	err error
}

// SweepSuperseded implements supersededSweeper.
func (f fakeSupersededSweeper) SweepSuperseded(context.Context) (stack.SupersededSweepResult, error) {
	return f.res, f.err
}

// recordCounts returns the integer attributes of r by name.
func recordCounts(r slog.Record) map[string]int64 {
	counts := map[string]int64{}

	r.Attrs(func(a slog.Attr) bool {
		if a.Value.Kind() == slog.KindInt64 {
			counts[a.Key] = a.Value.Int64()
		}

		return true
	})

	return counts
}

// errSweepStopped reports a sweep that stops before it ends.
var errSweepStopped = errors.New("the sweep stopped")

// TestSupersededSweepStepLogsCounts proves that the step logs the counts of a
// run that ends, and of a run that stops with an error, with the bytes that
// the run deleted.
func TestSupersededSweepStepLogsCounts(t *testing.T) {
	t.Parallel()

	res := stack.SupersededSweepResult{Deleted: 3, DeletedBytes: 4096, Kept: 2, Failed: 1}

	tests := []struct {
		name    string
		err     error
		level   slog.Level
		message string
	}{
		{
			name: "a run that ends", err: nil, level: slog.LevelInfo,
			message: "superseded checkpoint sweep: deleted the marked blobs that no row names",
		},
		{
			name: "a run that stops with an error", err: errSweepStopped, level: slog.LevelWarn,
			message: "superseded checkpoint sweep: stopped with an error",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkSupersededSweepStep(t, res, tc.err, tc.level, tc.message)
		})
	}
}

// checkSupersededSweepStep runs the step with res and errSweep, and checks its
// output and its single log record.
func checkSupersededSweepStep(
	t *testing.T, res stack.SupersededSweepResult, errSweep error, level slog.Level, message string,
) {
	t.Helper()

	handler := &logRecordHandler{mu: sync.Mutex{}, records: nil}
	srv := testServer(nil, "a")
	srv.logger = slog.New(handler)
	srv.supersededSweeper = fakeSupersededSweeper{res: res, err: errSweep}

	kind := srv.supersededSweepKind()
	if len(kind.Steps) != 1 {
		t.Fatalf("steps of the superseded sweep = %d, want one", len(kind.Steps))
	}

	var step durable.StepContext

	out, err := kind.Steps[0].Run(t.Context(), step)
	checkSupersededSweepOut(t, out, err, res, errSweep)

	records := handler.all()
	if len(records) != 1 || records[0].Level != level || records[0].Message != message {
		t.Fatalf("records = %+v, want one %s record %q", records, level, message)
	}

	checkSupersededSweepCounts(t, records[0], res)

	if errSweep != nil {
		checkSupersededSweepError(t, records[0], errSweep)
	}
}

// checkSupersededSweepOut checks the output and the error of the step.
func checkSupersededSweepOut(
	t *testing.T, out []byte, err error, res stack.SupersededSweepResult, wantErr error,
) {
	t.Helper()

	if wantErr != nil {
		if !errors.Is(err, wantErr) {
			t.Fatalf("run the step: %v, want the error of the sweep", err)
		}

		if out != nil {
			t.Fatalf("step output = %s with an error, want nil", out)
		}

		return
	}

	if err != nil {
		t.Fatalf("run the step: %v", err)
	}

	var got stack.SupersededSweepResult
	if decodeErr := json.Unmarshal(out, &got); decodeErr != nil || got != res {
		t.Fatalf("step output = %s, %v; want %+v", out, decodeErr, res)
	}
}

// checkSupersededSweepCounts checks the counts of a log record of a run.
func checkSupersededSweepCounts(t *testing.T, r slog.Record, res stack.SupersededSweepResult) {
	t.Helper()

	counts := recordCounts(r)
	if len(counts) != 4 || counts["deleted"] != int64(res.Deleted) ||
		counts["deleted_bytes"] != res.DeletedBytes || counts["kept"] != int64(res.Kept) ||
		counts["failed"] != int64(res.Failed) {
		t.Fatalf("counts of the record = %v, want the counts of the run %+v", counts, res)
	}
}

// checkSupersededSweepError checks the error attribute of a log record.
func checkSupersededSweepError(t *testing.T, r slog.Record, want error) {
	t.Helper()

	var got string

	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			got = a.Value.String()
		}

		return true
	})

	if got != want.Error() {
		t.Fatalf("error of the record = %q, want %q", got, want.Error())
	}
}

func TestTokenWarningSchedule(t *testing.T) {
	t.Parallel()

	s := testServer(nil, "one")
	s.tokens = new(accesstoken.Service)
	s.tokenWarnings = new(tokenwarnsvc.Service)
	specs := s.jobSchedules()
	var schedules, kinds int
	for i, spec := range specs {
		if spec.Kind == kindTokenWarning {
			schedules++
			if spec.Interval != time.Hour || i == 0 || specs[i-1].Kind != kindInactivity {
				t.Fatal("expected an hourly warning after inactivity")
			}
		}
	}

	for _, kind := range s.jobKinds() {
		if kind.Kind == kindTokenWarning && len(kind.Steps) == 1 {
			kinds++
		}
	}

	if schedules != 1 || kinds != 1 {
		t.Fatal("expected one token warning schedule and runner")
	}
}

// warningNamespaces returns the namespace service of the token warnings on st.
func warningNamespaces(t *testing.T, st namespace.Store) *namespace.Service {
	t.Helper()

	svc, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "local"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	return svc
}

func TestTokenWarningStep(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)
	at := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	cfg := defaultSettings()
	cfg.now = func() time.Time { return at }
	cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
	cfg.logger = slog.New(slog.DiscardHandler)

	authz, err := defaultAuthorizer(cfg)
	if err != nil {
		t.Fatal(err)
	}

	cfg.authorizer = authz

	tokens, err := newTokenService(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	s := testServer(cfg.durableStore, "one")
	s.tokens = tokens
	var workers assembleWorkersOut
	err = workers.configureTokenWarnings(cfg, tokens, warningNamespaces(t, st))
	s.tokenWarnings = workers.warnings
	if err != nil || s.tokenWarnings == nil {
		t.Fatal("missing token warning service")
	}

	savePrincipal(t, st, "prn-owner", "owner")
	var tok accesstoken.Token
	tok.ID, tok.PrincipalID, tok.Kind = "tok-test", "prn-owner", accesstoken.KindPersonal
	tok.Name, tok.CreatedBy, tok.MakerID = "test", "owner", tok.PrincipalID
	tok.CreatedAt, tok.ExpiresAt = at, at.Add(14*24*time.Hour)
	entry := storetest.ServerChange(at, accesstoken.Ref(tok.ID))
	err = st.CreateToken(t.Context(), tok, accesstoken.Digest{}, entry, accesstokentest.AllowFixture)
	if err != nil {
		t.Fatal(err)
	}

	var step durable.StepContext
	run := s.tokenWarningKind().Steps[0].Run
	for _, elapsed := range []time.Duration{0, time.Hour, 11 * 24 * time.Hour} {
		at = tok.CreatedAt.Add(elapsed)
		if _, runErr := run(t.Context(), step); runErr != nil {
			t.Fatal(runErr)
		}
	}

	rows, err := st.Notifications().After(t.Context(), notify.ServerScope(), 0, 3)
	if err != nil || len(rows) != 2 ||
		rows[0].Attributes["level"] != "soon" || rows[1].Attributes["level"] != "imminent" {
		t.Fatal("expected one warning at each boundary")
	}
}

func TestTokenWarningNeedsAuthorizer(t *testing.T) {
	t.Parallel()
	st := openScheduleChainStore(t)
	cfg := defaultSettings()
	cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
	cfg.logger, cfg.authorizer = slog.New(slog.DiscardHandler), nil
	var workers assembleWorkersOut
	err := workers.configureTokenWarnings(cfg, new(accesstoken.Service), nil)
	if err != nil || workers.warnings != nil {
		t.Fatal("warning worker configured without an authorizer")
	}
}

func TestTokenWarningNeedsOwnerReader(t *testing.T) {
	t.Parallel()
	st := openScheduleChainStore(t)
	cfg := defaultSettings()
	cfg.durableStore, cfg.sinks.store = st.DurableOperations(), st.NotificationSinks()
	cfg.namespaceStore = nil
	var workers assembleWorkersOut
	err := workers.configureTokenWarnings(cfg, new(accesstoken.Service), nil)
	if !errors.Is(err, errWarningOwner) || workers.warnings != nil {
		t.Fatal("warning worker configured without an owner reader")
	}
}
