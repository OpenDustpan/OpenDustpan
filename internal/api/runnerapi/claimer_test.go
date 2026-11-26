package runnerapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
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
		Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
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

	j := job.Job{
		ID:          id,
		NamespaceID: "",
		Spec: job.Spec{
			Unit: unit, Operation: job.OperationPlan, Purpose: "", Executor: job.ExecutorRunner,
			Location: job.Location{
				Connection: "github", Repository: "acme/infra", Ref: "main", Directory: "network", Revision: "abc123",
			},
			LocationSource: job.LocationSourceRequest,
			Steps: []job.Step{{
				Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil,
				Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
			}},
			Pool: pool, Profile: "prf-default", Edits: nil, Delivery: "",
			Defaulted: nil,
		},
		State:  job.StateQueued,
		Wait:   job.WaitNone,
		Reason: "",
		Phases: []job.Phase{{
			Kind: job.PhasePlan, Operation: "", Claims: 0, Executor: "", Steps: nil, StateVersion: "", Plan: nil,
			Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
		}},
		Current:        0,
		StartedBy:      "ada",
		Source:         job.SourceAPI,
		Agent:          "",
		AgentMode:      "",
		BreakGlass:     nil,
		Trigger:        nil,
		Delivery:       nil,
		Closed:         nil,
		Verification:   job.VerificationNone,
		IdempotencyKey: "",
		RequestHash:    "",
		Version:        0,
		CreatedAt:      time.Time{},
		UpdatedAt:      time.Time{},
		StateChangedAt: time.Time{},
	}

	start := &durable.StartRequest{Key: job.PhaseKey(j.ID, 0), Kind: job.RunnerKind(pool), Version: 1, Input: nil}

	stored, created, err := e.store.jobs.Create(t.Context(), j, start, e.fence, nil)
	if err != nil || !created {
		t.Fatalf("create job = created %v, %v; want a dispatched job", created, err)
	}

	return stored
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
		return job.NewClaimer(s.jobs, s.operations, s.namespaces, jobtest.NoGates{})
	})
}

// fixedGates is a job.GateGuard that answers with the gates that a case sets.
type fixedGates struct {
	mu       sync.Mutex
	enforced []job.EnforcedGate
}

// Enforced implements job.GateGuard.
func (g *fixedGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.enforced, nil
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

	guard := &fixedGates{mu: sync.Mutex{}, enforced: nil}
	e := newEnvWith(t, open, func(s stores) job.Claimer {
		return job.NewClaimer(s.jobs, s.operations, s.namespaces, guard)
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
	wantBlockedJob(t, w, "job-2", first.ID)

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

// wantBlockedJob checks that job id is blocked by the claim blocker.
func wantBlockedJob(t *testing.T, w *claimWorld, id, blocker string) {
	t.Helper()

	blocked := w.jobOf(t, id)
	if blocked.State != job.StateBlocked || blocked.Reason != job.BlockReason(blocker, "aws_instance.b") {
		t.Fatalf("job %s = %s, reason %q; want blocked with reason %q",
			id, blocked.State, blocked.Reason, job.BlockReason(blocker, "aws_instance.b"))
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
}

// registerClaimsInParallel registers one claim of each job at the same time.
func registerClaimsInParallel(t *testing.T, w *claimWorld, jobs ...string) []claimAnswer {
	t.Helper()

	var (
		mu      sync.Mutex
		answers []claimAnswer
		wg      sync.WaitGroup
	)

	for _, jobID := range jobs {
		wg.Go(func() {
			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(jobID),
				registerBody(w, jobID, "aws_instance.a"))

			mu.Lock()
			answers = append(answers, claimAnswer{job: jobID, status: status, raw: raw})
			mu.Unlock()
		})
	}

	wg.Wait()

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

// TestRefusedRetrySameIdempotent proves that a retry of a refused claim
// answers the same 409 and stores no second claim.
func TestRefusedRetrySameIdempotent(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a")

	firstRefusal := w.refuseOverlap(t, "aws_instance.a")
	retry := w.refuseOverlap(t, "aws_instance.a")
	if retry.Code != firstRefusal.Code || retry.Message != firstRefusal.Message {
		t.Fatalf("retry = %+v, want the same answer %+v", retry, firstRefusal)
	}

	claims := w.listClaims(t)
	if len(claims.Claims) != 2 {
		t.Fatalf("claims = %+v, want the accepted claim and one refused claim", claims.Claims)
	}

	var refused int

	for i := range claims.Claims {
		if claims.Claims[i].State == "refused" {
			refused++

			if claims.Claims[i].Blocker != first.ID {
				t.Errorf("refused claim blocker = %q, want %s", claims.Claims[i].Blocker, first.ID)
			}
		}
	}

	if refused != 1 {
		t.Fatalf("claims = %+v, want exactly one refused claim", claims.Claims)
	}
}

// TestRefusedClaimAuditEntry proves that the refusal writes one audit entry
// with the refused claim, the blocking claim and the overlap.
func TestRefusedClaimAuditEntry(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a")

	w.refuseOverlap(t, "aws_instance.a")

	claims := w.listClaims(t)
	if len(claims.Claims) != 2 {
		t.Fatalf("claims = %+v, want a refused claim", claims.Claims)
	}

	refused := claims.Claims[1]
	if refused.State != "refused" {
		t.Fatalf("claim = %+v, want refused", refused)
	}

	var found int

	for _, e := range w.store.Entries() {
		if e.ObjectID != refused.ID {
			continue
		}

		found++

		// The address is in a change, not in the reason: an address can be
		// longer than a reason.
		hasAddress := slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == "overlapAddress" && c.New == "aws_instance.a"
		})
		if e.JobID != "job-2" || !strings.Contains(e.Reason, refused.ID) || !strings.Contains(e.Reason, first.ID) ||
			strings.Contains(e.Reason, "aws_instance.a") || !hasAddress {
			t.Errorf("entry = %+v, want the refused claim %s, the blocker %s and the address change",
				e, refused.ID, first.ID)
		}
	}

	if found != 1 {
		t.Fatalf("audit entries for the refused claim = %d, want 1", found)
	}
}

// TestClaimReleasedAtEnd proves that a claim over the resource is accepted
// after the blocking claim ends.
func TestClaimReleasedAtEnd(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	w.registerClaim(t, "job-1", "aws_instance.a")

	w.refuseOverlap(t, "aws_instance.a")

	now := time.UnixMilli(w.clock.Load()).UTC()

	n, err := w.registry.ReleaseByJob(t.Context(), w.env.fence, "job-1", now)
	if err != nil || n != 1 {
		t.Fatalf("release = %d, %v; want one ended claim", n, err)
	}

	third := w.registerClaim(t, "job-3", "aws_instance.a")
	checkAccepted(t, w, "claim after the release", third)
}

// TestBlockedStaysBlockedAfterBlockerEnds proves that the job stays blocked
// after the accepted claim that blocked it ends.
func TestBlockedStaysBlockedAfterBlockerEnds(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	w.registerClaim(t, "job-1", "aws_instance.a")

	w.refuseOverlap(t, "aws_instance.a")

	now := time.UnixMilli(w.clock.Load()).UTC()

	if _, err := w.registry.ReleaseByJob(t.Context(), w.env.fence, "job-1", now); err != nil {
		t.Fatalf("release: %v", err)
	}

	if got := w.jobOf(t, "job-2"); got.State != job.StateBlocked {
		t.Fatalf("job after the blocker ended = %s, want blocked", got.State)
	}
}

// TestRefusedClaimReadDeniedWithoutJobRead proves that a caller that may
// read the workspace but not its jobs learns neither the blocker nor the
// address of a refused claim.
func TestRefusedClaimReadDeniedWithoutJobRead(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, denyJobReadAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a")

	w.refuseOverlap(t, "aws_instance.a")

	status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil)
	if status != http.StatusNotFound {
		t.Fatalf("list without job:read = %d %s, want 404", status, raw)
	}

	if strings.Contains(string(raw), first.ID) || strings.Contains(string(raw), "aws_instance.a") {
		t.Fatalf("list answer %s names the blocker or the address", raw)
	}
}
