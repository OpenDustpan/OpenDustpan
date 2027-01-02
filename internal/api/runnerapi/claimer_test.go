package runnerapi_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// unitOf makes the OpenTofu workspace name in the namespace of fence and
// returns its unit reference with the stable unit ID.
func unitOf(t *testing.T, s stores, fence namespace.Fence, name string) identity.Object {
	t.Helper()

	ref, err := workspace.ParseName(name)
	if err != nil {
		t.Fatalf("workspace name: %v", err)
	}

	now := time.UnixMilli(1_700_000_000_000).UTC()

	w := workspace.Workspace{
		NamespaceID:  "",
		CreatedAt:    now,
		UpdatedAt:    now,
		Lock:         workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
		LastRelease:  workspace.NoRelease(),
		ID:           workspace.ID(ident.NewID("ws-")),
		Ref:          workspace.Ref{Namespace: fence.Namespace, Name: ref},
		Revision:     1,
		Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}
	if err = s.units.CreateWorkspace(t.Context(), w, fence); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	entries, err := s.units.ListUnits(t.Context(), fence.Namespace)
	if err != nil {
		t.Fatalf("list units: %v", err)
	}

	for i := range entries {
		if entries[i].Tool == "opentofu" && entries[i].Name == name {
			unit, unitErr := identity.UnitObject("opentofu", fence.Namespace, name)
			if unitErr != nil {
				t.Fatalf("unit object: %v", unitErr)
			}

			return unit.WithUnitID(entries[i].UnitID)
		}
	}

	t.Fatalf("unit %s is not in the inventory", name)

	return identity.Object{}
}

// dispatchPlan stores a plan job of the pool on unit, with its phase
// dispatched as a durable operation of the kind of the pool.
func dispatchPlan(t *testing.T, e *env, pool string, unit identity.Object) job.Job {
	t.Helper()

	return dispatchJob(t, e, job.ID(ident.NewID(job.IDPrefix)), pool, unit)
}

// dispatchJob stores the plan job id of the pool on unit, with its phase
// dispatched as a durable operation of the kind of the pool.
func dispatchJob(t *testing.T, e *env, id job.ID, pool string, unit identity.Object) job.Job {
	t.Helper()

	return dispatchOperation(t, e, id, dispatchSpec{pool: pool, unit: unit, operation: job.OperationPlan})
}

// dispatchSpec is what a dispatched job is for.
type dispatchSpec struct {
	pool      string
	unit      identity.Object
	operation job.Operation
}

// dispatchOperation is dispatchJob for a job of any operation. A job that applies has
// an apply phase after its plan phase.
func dispatchOperation(t *testing.T, e *env, id job.ID, spec dispatchSpec) job.Job {
	t.Helper()
	return dispatchWithInputs(t, e, id, spec, nil)
}

func dispatchWithInputs(
	t *testing.T, e *env, id job.ID, spec dispatchSpec, inputs func(*job.Spec) int,
) job.Job {
	t.Helper()

	j := job.Job{
		Intent: nil, NoPush: nil, Cleanup: nil,
		ID:          id,
		NamespaceID: "",
		Spec: job.Spec{
			Unit: spec.unit, Operation: spec.operation, Purpose: "", Executor: job.ExecutorRunner,
			Location: job.Location{
				Connection: "github", Repository: "acme/infra", Ref: "main", Directory: "network", Revision: "abc123",
			},
			LocationSource: job.LocationSourceRequest,
			Steps: []job.Step{{
				Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil,
				Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
			}},
			Pool: spec.pool, Profiles: nil, Edits: nil, Delivery: "",
			Defaulted:    nil,
			RefProtected: false,
		},
		State: job.StateQueued,
		Wait:  job.WaitNone, WaitsFor: "",
		Reason: "",
		Phases: []job.Phase{{
			Kind: job.PhasePlan, Operation: "", Claims: 0, Executor: "", Steps: nil, StateVersion: "", Plan: nil,
			Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
			ProxyLogs: nil, Refusals: nil,
			Waits:      0,
			HeldToken:  0,
			Decision:   nil,
			Earlier:    nil,
			ReportedAt: time.Time{},
		}},
		Current:          0,
		StartedBy:        "ada",
		Source:           job.SourceAPI,
		Agent:            "",
		AgentMode:        "",
		BreakGlass:       nil,
		Trigger:          nil,
		Delivery:         nil,
		Closed:           nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "",
		RequestHash:      "",
		Version:          0,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}

	if spec.operation != job.OperationPlan {
		apply := j.Phases[0]
		apply.Kind = job.PhaseApply
		j.Phases = append(j.Phases, apply)
	}

	j.Spec = j.Spec.WithExecution(planLimit(t))
	version := job.PhaseVersion
	if inputs != nil {
		version = inputs(&j.Spec)
	}
	start := &durable.StartRequest{
		Key:     job.PhaseKey(j.ID, 0),
		Kind:    job.RunnerKind(spec.pool),
		Version: version,
		Input:   nil,
	}

	stored, created, err := e.store.jobs.Create(t.Context(), j, start, e.fence, nil)
	if err != nil || !created {
		t.Fatalf("create job = created %v, %v; want a dispatched job", created, err)
	}

	return stored
}

// The time limits of the phases of each job of dispatchJob and of each job of the session
// tests. The limit of the apply is below the sum of the step timeouts of the session tests,
// so it changes the deadline of the claim.
const (
	planTimeLimit  = 10 * time.Minute
	applyTimeLimit = 2 * time.Minute
)

// testProfileID is the profile that gives the time limit.
const testProfileID = "prf-default"

// testRevisions is a revision check that knows only the revision of planExecution.
type testRevisions struct{}

// Usable checks the revision of the job.
func (testRevisions) Usable(_ context.Context, ns namespace.Name, profileID string, revision int) error {
	if ns.String() == "acme" && profileID == testProfileID && revision == 1 {
		return nil
	}

	return &job.ExecutionRefusedError{
		Reason: job.ExecutionPlanRevision, Source: job.SourceProfile, Version: "", Detail: "an unknown revision",
	}
}

// planExecution returns evidence with both time limits, as a profile gives it.
func planExecution() (job.Execution, error) {
	e, err := job.NewExecution(job.DefaultOrigin(), map[job.PhaseKind]time.Duration{
		job.PhasePlan: planTimeLimit, job.PhaseApply: applyTimeLimit,
	},
		job.ProfileOrigin(testProfileID, 1, "sha256:"+strings.Repeat("0a", 32)))
	if err != nil {
		return e, fmt.Errorf("evidence of the test: %w", err)
	}

	return e, nil
}

func planLimit(t *testing.T) job.Execution {
	t.Helper()

	e, err := planExecution()
	if err != nil {
		t.Fatal(err)
	}

	return e
}

// TestPollGetsThePhaseOfAJob proves that a runner poll finds the phase of a
// real job through the job claimer on the SQL stores: the claimer moves the
// job to running, the work names the job and its phase, and a second poll
// finds nothing.
func TestPollGetsThePhaseOfAJob(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			pollGetsPhase(t, b.open)
		})
	}
}

func pollGetsPhase(t *testing.T, open func(t *testing.T) stores) {
	t.Helper()

	e := newJobEnv(t, open)
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	if work := r.poll(0); work != nil {
		t.Fatalf("poll with no job = %+v, want 204", work)
	}

	j := dispatchPlan(t, e, pool, unitOf(t, e.store, e.fence, "network"))

	work := r.poll(2 * time.Second)
	if work == nil || work.Job != string(j.ID) || work.Phase != 0 || work.Token != 1 ||
		work.Operation != j.Phases[0].Operation {
		t.Fatalf("poll = %+v, want phase 0 of job %s with token 1 on operation %s", work, j.ID, j.Phases[0].Operation)
	}

	if want := runner.LimitsFor(j.Spec.Steps, planTimeLimit).Deadline; work.Deadline.Std() != want {
		t.Errorf("deadline = %v, want %v from the time limit of the plan phase", work.Deadline.Std(), want)
	}

	checkRunning(t, e, j.ID, r.id)

	if again := r.poll(0); again != nil {
		t.Fatalf("second poll = %+v, want 204: the phase has a claim", again)
	}
}

// checkRunning checks that the job id runs its first phase, on the first
// claim of the runner.
func checkRunning(t *testing.T, e *env, id job.ID, runnerID string) {
	t.Helper()

	got, err := e.store.jobs.Get(t.Context(), id)
	if err != nil || got.State != job.StateRunning || got.Phases[0].Claims != 1 || got.Phases[0].Executor != runnerID {
		t.Fatalf("job after the poll = %s, %d claims, executor %q, %v; want running with 1 claim of runner %s",
			got.State, got.Phases[0].Claims, got.Phases[0].Executor, err, runnerID)
	}
}

// newJobEnv is newEnvOn with the real job claimer in place of the claimer of
// the other tests.
func newJobEnv(t *testing.T, open func(t *testing.T) stores) *env {
	t.Helper()

	return newEnvWith(t, open, func(s stores) job.Claimer {
		return job.NewClaimer(
			s.jobs,
			s.operations,
			s.namespaces,
			jobtest.NoGates{},
			job.WithRevisionCheck(testRevisions{}),
		)
	})
}

// fixedGates is a job.GateGuard that answers with the gates that a case sets.
type fixedGates struct {
	mu       sync.Mutex
	enforced []job.EnforcedGate
	err      error
}

// Enforced implements job.GateGuard.
func (g *fixedGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.enforced, g.err
}

// MissingParts implements job.GateGuard.
func (*fixedGates) MissingParts() error { return nil }

// fail makes err the next answer of the guard. A nil err ends the failure.
func (g *fixedGates) fail(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.err = err
}

// set makes enforced the next answer.
func (g *fixedGates) set(enforced []job.EnforcedGate) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.enforced = enforced
}

// TestPollMeetsTheGatesOfTheUnit proves, through the runner protocol, that a
// gate saved after a job was dispatched stops the claim of its phase: the
// poll finds no work, the job fails with the name of the gate, and the phase
// has no claim. The poll after the gate is gone takes the next job.
func TestPollMeetsTheGatesOfTheUnit(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			pollMeetsGates(t, b.open)
		})
	}
}

func pollMeetsGates(t *testing.T, open func(t *testing.T) stores) {
	t.Helper()

	guard := &fixedGates{mu: sync.Mutex{}, enforced: nil, err: nil}
	e := newEnvWith(t, open, func(s stores) job.Claimer {
		return job.NewClaimer(s.jobs, s.operations, s.namespaces, guard, job.WithRevisionCheck(testRevisions{}))
	})
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	unit := unitOf(t, e.store, e.fence, "network")
	j := dispatchPlan(t, e, pool, unit)

	// The gate comes after the dispatch, before the poll.
	guard.set([]job.EnforcedGate{{Scope: "unit", ID: "no-plans", Point: "state.write"}})

	if work := r.poll(0); work != nil {
		t.Fatalf("poll with an enforced gate = %+v, want 204", work)
	}

	got, err := e.store.jobs.Get(t.Context(), j.ID)
	if err != nil || got.State != job.StateFailed || got.Phases[0].Claims != 0 ||
		!strings.Contains(got.Reason, "no-plans at state.write") {
		t.Fatalf("job after the refused poll = %s, %d claims, reason %q, %v; want failed by the gate no-plans",
			got.State, got.Phases[0].Claims, got.Reason, err)
	}

	guard.set(nil)

	next := dispatchPlan(t, e, pool, unit)

	if work := r.poll(2 * time.Second); work == nil || work.Job != string(next.ID) {
		t.Fatalf("poll with no gate = %+v, want the phase of job %s", work, next.ID)
	}
}

// jobOf reads the job id of the world.
func (w *claimWorld) jobOf(t *testing.T, id string) job.Job {
	t.Helper()

	got, err := w.env.store.jobs.Get(t.Context(), job.ID(id))
	if err != nil {
		t.Fatalf("read job %s: %v", id, err)
	}

	return got
}

// listClaims lists the claims of the world with the token of job-1.
func (w *claimWorld) listClaims(t *testing.T) claimListDoc {
	t.Helper()

	status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil)
	if status != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", status, raw)
	}

	return decodeClaimList(t, raw)
}

// refuseOverlap sends an overlapping claim of job-2 and returns its refusal.
func (w *claimWorld) refuseOverlap(t *testing.T, addresses ...string) claimErrorDoc {
	t.Helper()

	const jobID = "job-2"

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(jobID), registerBody(w, jobID, addresses...))
	if status != http.StatusConflict {
		t.Fatalf("refusal of %s = %d %s, want 409", jobID, status, raw)
	}

	return decodeClaimError(t, raw)
}

// TestClaimRefusedNamesBlocker proves that an overlapping claim of a runner
// job answers 409 with the blocking claim and the shared address, stores the
// refused claim, and moves its job to blocked with that claim.
func TestClaimRefusedNamesBlocker(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a", "aws_instance.b")

	refused := w.refuseOverlap(t, "aws_instance.b", "aws_instance.z")
	if refused.Code != "claim-overlap" {
		t.Errorf("code = %q, want claim-overlap", refused.Code)
	}

	if !strings.Contains(refused.Message, first.ID) || !strings.Contains(refused.Message, "aws_instance.b") {
		t.Errorf("message %q names no blocker %s at aws_instance.b", refused.Message, first.ID)
	}

	claims := w.listClaims(t)
	if len(claims.Claims) != 2 {
		t.Fatalf("claims = %+v, want the accepted claim and one refused claim", claims.Claims)
	}

	wantRefusedClaim(t, claims.Claims[1], first.ID)
	wantBlockedJob(t, w, first.ID)

	if w.jobOf(t, "job-1").State != job.StateDispatched {
		t.Fatalf("job of the accepted claim = %s, want dispatched", w.jobOf(t, "job-1").State)
	}
}

// wantRefusedClaim checks the stored refusal of job-2.
func wantRefusedClaim(t *testing.T, c claimDoc, blocker string) {
	t.Helper()

	if c.State != "refused" || c.Blocker != blocker || c.Overlap != "aws_instance.b" || c.JobID != "job-2" {
		t.Fatalf("refused claim = %+v, want state refused, blocker %s, overlap aws_instance.b", c, blocker)
	}
}

// wantBlockedJob checks that job-2 is blocked by the claim blocker.
func wantBlockedJob(t *testing.T, w *claimWorld, blocker string) {
	t.Helper()

	blocked := w.jobOf(t, "job-2")
	if blocked.State != job.StateBlocked ||
		blocked.Reason != job.BlockReason(blocker, "aws_instance.b") {
		t.Fatalf(
			"job job-2 = %s, reason %q; want blocked with reason %q",
			blocked.State,
			blocked.Reason,
			job.BlockReason(blocker, "aws_instance.b"),
		)
	}
}

// TestParallelOverlappingClaimsOneWinner proves that two overlapping
// registrations of one workspace in parallel give one accepted claim and one
// refused claim that names it.
func TestParallelOverlappingClaimsOneWinner(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	answers := registerClaimsInParallel(t, w, "job-1", "job-2")
	order := splitClaimAnswers(t, answers)

	accepted := decodeClaim(t, order.winner.raw)
	refusal := decodeClaimError(t, order.loser.raw)

	if !strings.Contains(refusal.Message, accepted.ID) {
		t.Fatalf("refusal %q names no winner %s", refusal.Message, accepted.ID)
	}

	claims := w.listClaims(t)
	if len(claims.Claims) != 2 {
		t.Fatalf("claims = %+v, want one accepted and one refused claim", claims.Claims)
	}

	wantClaimCounts(t, claims, accepted.ID)
}

// claimAnswer is one answer of a parallel claim registration.
type claimAnswer struct {
	job    string
	status int
	raw    []byte
	err    error
}

// registerClaimsInParallel registers one claim of each job at the same time.
func registerClaimsInParallel(t *testing.T, w *claimWorld, jobs ...string) []claimAnswer {
	t.Helper()

	var (
		mu      sync.Mutex
		answers []claimAnswer
		wg      sync.WaitGroup
	)

	// The goroutines do not fail the test: FailNow must run on the test
	// goroutine, so each one returns its error in its answer.
	for _, jobID := range jobs {
		auth, body := w.bearer(jobID), registerBody(w, jobID, "aws_instance.a")

		wg.Go(func() {
			status, raw, err := w.tryCall(t.Context(), http.MethodPost, claimPath(w.wsID), auth, body)

			mu.Lock()
			answers = append(answers, claimAnswer{job: jobID, status: status, raw: raw, err: err})
			mu.Unlock()
		})
	}

	wg.Wait()

	for _, a := range answers {
		if a.err != nil {
			t.Fatalf("register the claim of %s: %v", a.job, a.err)
		}
	}

	return answers
}

// claimSplit is the accepted answer and the refused answer.
type claimSplit struct {
	winner claimAnswer
	loser  claimAnswer
}

// splitClaimAnswers returns the accepted answer and the refused answer.
func splitClaimAnswers(t *testing.T, answers []claimAnswer) claimSplit {
	t.Helper()

	var split claimSplit

	for _, a := range answers {
		switch a.status {
		case http.StatusCreated:
			split.winner = a
		case http.StatusConflict:
			split.loser = a
		default:
			t.Fatalf("register %s = %d %s, want 201 or 409", a.job, a.status, a.raw)
		}
	}

	if split.winner.job == "" || split.loser.job == "" {
		t.Fatalf("answers = %+v, want one 201 and one 409", answers)
	}

	return split
}

// wantClaimCounts checks that claims hold one accepted claim and one refused
// claim of the accepted claim blocker.
func wantClaimCounts(t *testing.T, claims claimListDoc, accepted string) {
	t.Helper()

	var acceptedCount, refusedCount int

	for i := range claims.Claims {
		switch claims.Claims[i].State {
		case "accepted":
			acceptedCount++
		case "refused":
			refusedCount++

			if claims.Claims[i].Blocker != accepted {
				t.Errorf("refused claim blocker = %q, want the winner %s", claims.Claims[i].Blocker, accepted)
			}
		default:
			t.Fatalf("claim %d has state %q, want accepted or refused", i, claims.Claims[i].State)
		}
	}

	if acceptedCount != 1 || refusedCount != 1 {
		t.Fatalf("claims = %+v, want 1 accepted and 1 refused", claims.Claims)
	}
}

// errGatesDown is the error of a guard that cannot read the gates.
var errGatesDown = errors.New("store is down")

// TestPollKeepsThePhaseWhenTheGatesCannotBeRead proves, through the runner
// protocol, that a guard that cannot read the gates does not fail the job and
// does not let the claim run: the phase has no claim, and the poll after the
// guard recovers takes it.
func TestPollKeepsThePhaseWhenTheGatesCannotBeRead(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			pollKeepsPhaseOnGateReadError(t, b.open)
		})
	}
}

func pollKeepsPhaseOnGateReadError(t *testing.T, open func(t *testing.T) stores) {
	t.Helper()

	var logs syncBuffer

	log := slog.New(slog.NewTextHandler(&logs, nil))
	guard := &fixedGates{mu: sync.Mutex{}, enforced: nil, err: errGatesDown}
	e := newEnvWith(t, open, func(s stores) job.Claimer {
		return job.NewClaimer(
			s.jobs,
			s.operations,
			s.namespaces,
			guard,
			job.WithRevisionCheck(testRevisions{}),
			job.WithClaimerLogger(log),
		)
	})
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	j := dispatchPlan(t, e, pool, unitOf(t, e.store, e.fence, "network"))

	// The poll answers with the generic unavailable error: the text of the
	// cause stays in the log.
	status, body := r.call(protocol.PathPoll, protocol.PollRequest{
		Wait: protocol.FromStd(0), AssignmentVersion: runner.AssignmentVersion,
	})
	if status != http.StatusInternalServerError || strings.Contains(string(body), "store is down") {
		t.Fatalf("poll with an unreadable gate = %d %s, want 500 with no cause", status, body)
	}

	got, err := e.store.jobs.Get(t.Context(), j.ID)
	if err != nil || got.State == job.StateFailed || got.Phases[0].Claims != 0 {
		t.Fatalf("job after the failed read = %s, %d claims, %v; want not failed and no claim",
			got.State, got.Phases[0].Claims, err)
	}

	// The log holds the cause, the job and the unit at error level.
	for _, want := range []string{"level=ERROR", "store is down", "job=" + string(j.ID), "unit="} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log = %q, want %q", logs.String(), want)
		}
	}

	guard.fail(nil)

	if work := r.poll(2 * time.Second); work == nil || work.Job != string(j.ID) {
		t.Fatalf("poll after the guard recovers = %+v, want the phase of job %s", work, j.ID)
	}
}

func TestPollSkipCounterCountsJobsAfterTheBound(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkPollSkipCounter(t, b.open)
		})
	}
}

func checkPollSkipCounter(t *testing.T, open func(t *testing.T) stores) {
	t.Helper()

	observed := metrics.NewServerMetrics("test", time.UnixMilli(1_700_000_000_000).UTC())
	e := newEnvWith(t, open, func(s stores) job.Claimer {
		return job.NewClaimer(
			s.jobs,
			s.operations,
			s.namespaces,
			jobtest.NoGates{},
			job.WithRevisionCheck(testRevisions{}),
			job.WithPollSkipCounter(observed.AddRunnerPollSkippedJobs),
		)
	})
	pool := e.createPool()
	r := e.newRunner("builder-1")
	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	// Spread the queue over workspaces to stay below the limit of
	// open jobs for one workspace.
	var units [8]identity.Object
	for i := range units {
		units[i] = unitOf(t, e.store, e.fence, "network-"+strconv.Itoa(i))
	}

	// Each successful poll takes one job from the queue.
	queued := 0
	for _, tc := range []struct{ matching, want int }{{10, 0}, {64, 0}, {70, 6}, {69, 11}} {
		for i := queued; i < tc.matching; i++ {
			dispatchPlan(t, e, pool, units[i%len(units)])
		}
		if r.poll(0) == nil {
			t.Fatal("poll returned no assignment")
		}
		queued = tc.matching - 1

		var out strings.Builder
		if err := observed.Write(&out); err != nil {
			t.Fatalf("write metrics: %v", err)
		}
		want := "dustpan_runner_poll_skipped_jobs_total " + strconv.Itoa(tc.want)
		if !strings.Contains(out.String(), "\n"+want+"\n") {
			t.Fatalf("with %d matching jobs, want %q", tc.matching, want)
		}
	}
}

// TestPollRefusesAClassifiedStarter proves, through the runner protocol, that a
// step of a phase that runs still gets its token after the starter of the job
// got a classification, and that the next job of that starter does not run: the
// poll finds no work, and the job fails with a reason that names the
// classification.
func TestPollRefusesAClassifiedStarter(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			e := newTokenEnvOn(t, b.open, 0, 0)
			e.launch()

			// The job waits for the runner during the classification.
			waiting := dispatchCredentialsJob(t, e.env, credentialsJob{
				pool: e.pool, unit: unitOf(t, e.store, e.fence, "storage"), timeout: 0, starterID: e.starter.ID,
			})
			e.store.classify(e.starter.ID)

			if status, body := e.ask("plan"); status != http.StatusOK {
				t.Fatalf("credentials of a step that runs = %d %s, want 200", status, body)
			}

			if work := e.runner.poll(0); work != nil {
				t.Fatalf("poll = %+v, want 204", work)
			}

			got, err := e.store.jobs.Get(t.Context(), waiting.ID)
			if err != nil || got.State != job.StateFailed || got.Phases[0].Claims != 0 ||
				!strings.Contains(got.Reason, "has a classification") {
				t.Fatalf("job = %s, %d claims, reason %q, %v; want failed by the classification",
					got.State, got.Phases[0].Claims, got.Reason, err)
			}
		})
	}
}
