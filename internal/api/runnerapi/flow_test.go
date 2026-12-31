//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestFakeRunnerLifecycle drives the protocol as a runner does: it joins,
// polls for a phase, sends a heartbeat, gets the handoff token, renews the
// claim, and sees the end of the claim.
func TestFakeRunnerLifecycle(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	work := claimFirstPhase(t, e, r, pool)

	beat := r.heartbeat(
		work.Operation,
	)

	if len(beat.Lost) != 0 || len(beat.Cancel) != 0 || beat.RotateKey || beat.Draining {
		t.Fatalf("heartbeat = %+v, want nothing to report", beat)
	}

	handoff := r.handoff(work.Operation)
	renewed := r.renew(
		work.Operation,
	)

	if renewed.SessionOpen || renewed.Canceled || !renewed.ExpiresAt.After(time.Now()) {
		t.Fatalf("renew = %+v, want a later expiry", renewed)
	}

	if renewed.Lease.Std() != runner.DefaultLease {
		t.Fatalf("the lease of the renewal = %v, want %v", renewed.Lease.Std(), runner.DefaultLease)
	}

	endAfterSession(t, e, r, work.Operation, handoff)
}

// endAfterSession opens the job session of the launcher with the handoff
// token, as the session path will, ends the phase as the job service does,
// and proves that the runner then sees the claim lost.
func endAfterSession(t *testing.T, e *env, r *fakeRunner, operation, handoff string) {
	t.Helper()

	// The session paths of the protocol are not part of this slice.
	launcherKey := runner.Key{Public: mustKey(t), CreatedAt: time.Time{}}

	kind := runner.SessionKindLauncher

	_, err := e.store.runners.OpenSession(
		t.Context(),
		sha256Hex(handoff),
		runner.SessionOpen{Kind: kind, Key: launcherKey, StepUser: nil},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	if renewed := r.renew(operation); !renewed.SessionOpen {
		t.Fatalf("renew with a session = %+v, want sessionOpen", renewed)
	}

	op, err := e.store.operations.Get(t.Context(), durable.ID(operation))
	if err != nil {
		t.Fatalf("get operation: %v", err)
	}

	if err = e.store.operations.Complete(t.Context(), op.Claim); err != nil {
		t.Fatalf("complete: %v", err)
	}

	if beat := r.heartbeat(operation); len(beat.Lost) != 1 || beat.Lost[0] != operation {
		t.Fatalf("heartbeat after the end = %+v, want the claim lost", beat)
	}
}

// claimFirstPhase proves that a poll finds no work before an operation
// starts, and that the poll after the start gets the phase with the first
// claim token and the lease of the pool.
func claimFirstPhase(t *testing.T, e *env, r *fakeRunner, pool string) *protocol.Work {
	t.Helper()

	if work := r.poll(0); work != nil {
		t.Fatalf("poll with no operation = %+v, want 204", work)
	}

	e.startOperation(pool)

	work := r.poll(2 * time.Second)
	if work == nil || work.Job != phaseKey || work.Token != 1 || work.Lease.Std() != runner.DefaultLease {
		t.Fatalf("poll = %+v, want the phase %s with token 1 and the default lease", work, phaseKey)
	}

	return work
}

// heartbeat sends a heartbeat that names the claims and returns the answer.
func (f *fakeRunner) heartbeat(claims ...string) protocol.HeartbeatResponse {
	f.e.t.Helper()

	status, body := f.call(protocol.PathHeartbeat, protocol.Heartbeat{Claims: claims, Free: 1})
	if status != http.StatusOK {
		f.e.t.Fatalf("heartbeat = %d %s, want 200", status, body)
	}

	var beat protocol.HeartbeatResponse

	decode(f.e.t, body, &beat)

	return beat
}

// handoff asks for the handoff token of the claim and returns its secret.
func (f *fakeRunner) handoff(operation string) string {
	f.e.t.Helper()

	status, body := f.call(opPath(operation, "handoff"), nil)

	var resp protocol.HandoffResponse

	decode(f.e.t, body, &resp)

	if status != http.StatusOK || !strings.HasPrefix(resp.HandoffToken, runner.HandoffTokenPrefix) {
		f.e.t.Fatalf("handoff = %d %s, want 200 with a dph_ token", status, body)
	}

	return resp.HandoffToken
}

// renew renews the claim as the runner and returns the answer.
func (f *fakeRunner) renew(operation string) protocol.RenewResponse {
	f.e.t.Helper()

	status, body := f.call(opPath(operation, "renew"), nil)
	if status != http.StatusOK {
		f.e.t.Fatalf("renew = %d %s, want 200", status, body)
	}

	var resp protocol.RenewResponse

	decode(f.e.t, body, &resp)

	return resp
}

func mustKey(t *testing.T) []byte {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	return pub
}

// TestRetryAfterBlockGets401 proves that a retry of the register call with the
// job token of a job that the overlap refusal blocked answers 401 and stores no
// second claim. The route runs the real checks of the jobtoken service; the
// job state that those checks read is copied from the job store after the
// refusal, so a route that skipped the job state check would not answer 401.
func TestRetryAfterBlockGets401(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a", "aws_instance.b")

	refused := w.refuseOverlap(t, "aws_instance.b", "aws_instance.z")
	if refused.Code != "claim-overlap" || !strings.Contains(refused.Message, first.ID) {
		t.Fatalf("refusal = %+v, want claim-overlap naming %s", refused, first.ID)
	}

	wantBlockedJob(t, w, first.ID)
	w.mirrorJobState(t, "job-2")

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
		registerBody(w, "job-2", "aws_instance.b", "aws_instance.z"))
	if status != http.StatusUnauthorized {
		t.Fatalf("retry of job-2 after the block = %d %s, want 401", status, raw)
	}

	claims := w.listClaims(t)
	if len(claims.Claims) != 2 {
		t.Fatalf("claims = %+v, want the accepted claim and one refused claim", claims.Claims)
	}

	wantRefusedClaim(t, claims.Claims[1], first.ID)
	wantBlockedJob(t, w, first.ID)
}

// TestRefusalReachesEndStateForHostileAddress proves that a refusal always
// reaches its end state. An address at the longest valid size ends the job as
// blocked: 409, state blocked, and 401 on the retry. A long address and an
// address with a hidden character get 422 at the first registration, so no
// claim holds them and no later refusal depends on them. No answer is a 500.
func TestRefusalReachesEndStateForHostileAddress(t *testing.T) {
	t.Parallel()

	for name, address := range map[string]string{
		"256 characters":         strings.Repeat("a", 256),
		"256 multi-byte letters": strings.Repeat("é", 256),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			wantBlockedAtValidAddress(t, address)
		})
	}

	for name, address := range hostileAddresses() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			wantHostileAddressRefused(t, address)
		})
	}
}

// wantBlockedAtValidAddress registers an accepted claim of job-1 at address,
// refuses job-2 at the same address with 409, and expects job-2 blocked and its
// retry answered 401.
func wantBlockedAtValidAddress(t *testing.T, address string) {
	t.Helper()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", address)

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
		registerBody(w, "job-2", address))
	if status != http.StatusConflict {
		t.Fatalf("refusal of job-2 = %d %s, want 409", status, raw)
	}

	blocked := w.jobOf(t, "job-2")
	if blocked.State != job.StateBlocked || !strings.HasPrefix(blocked.Reason, "claim "+first.ID+" overlaps ") {
		t.Fatalf("job-2 = %s, reason %q; want blocked by %s", blocked.State, blocked.Reason, first.ID)
	}

	w.mirrorJobState(t, "job-2")

	status, raw = w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
		registerBody(w, "job-2", address))
	if status != http.StatusUnauthorized {
		t.Fatalf("retry of job-2 after the block = %d %s, want 401", status, raw)
	}
}

// wantHostileAddressRefused expects 422 for the register of address by each of
// two jobs, and no stored claim.
func wantHostileAddressRefused(t *testing.T, address string) {
	t.Helper()

	w := newClaimWorld(t, allowAllAuthorizer{})

	for _, jobID := range []string{"job-1", "job-2"} {
		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(jobID),
			registerBody(w, jobID, address))
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("register of %s = %d %s, want 422", jobID, status, raw)
		}
	}

	if n := w.claimCount(t); n != 0 {
		t.Fatalf("the list holds %d claims, want none", n)
	}
}

// mirrorJobState copies the state of the job of jobID from the job store into
// the token matches that the fake token store serves. The fake keeps the token
// rows only; the state comes from the job store, and the jobtoken service still
// runs every check on it.
func (w *claimWorld) mirrorJobState(t *testing.T, jobID string) {
	t.Helper()

	state := w.jobOf(t, jobID).State

	for d := range w.tokens.matches {
		m := w.tokens.matches[d]
		if string(m.Token.JobID) != jobID {
			continue
		}

		m.Claim.JobState = state
		w.tokens.matches[d] = m
	}
}

// applyJobs is the job reader of the apply cases: the job of the OpenTofu
// workspace unit, with a plan phase at index 0 and the apply phase at index 1.
type applyJobs struct {
	*sessionJobs

	unit identity.Object
	// operation is the operation of the claim, which applyClaimer sets.
	operation atomic.Pointer[string]
}

func (f *applyJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := f.sessionJobs.Get(ctx, id)
	if err != nil {
		return job.Job{}, err
	}

	j.Spec.Unit = f.unit
	// The plan phase stored a plan, so the apply phase may run.
	j.Phases[0].Plan = storedPlan()
	// The claim of the job is for this plan.
	j.Phases[0].Plan.ID = claimplantest.ManagedID(string(id))
	j.Phases = append(j.Phases, job.Phase{
		Kind: job.PhaseApply, Operation: string(id), Claims: 1, Executor: "", Steps: nil, StateVersion: "",
		Plan: nil, Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
		ProxyLogs: nil, Refusals: nil,
		Waits:     0,
		HeldToken: 0,
		Decision:  nil,
		Earlier:   nil,
	})

	if op := f.operation.Load(); op != nil {
		for i := range j.Phases {
			j.Phases[i].Operation = *op
		}
	}

	return j, nil
}

// applyClaimer hands out the apply phase of the job that the case names.
type applyClaimer struct {
	*sessionClaimer

	jobID string
	jobs  *applyJobs
}

func (c *applyClaimer) Claim(ctx context.Context, req job.ClaimRequest) (job.Assignment, error) {
	a, err := c.sessionClaimer.Claim(ctx, req)
	if err != nil {
		return job.Assignment{}, err
	}

	a.Claim.Job, a.Claim.Phase = job.ID(c.jobID), 1

	if c.jobs != nil {
		op := string(a.Claim.Claim.Operation)
		c.jobs.operation.Store(&op)
	}

	return a, nil
}

// newApplyEnv serves a handler that uses the claim registry of w, and joins a
// runner that holds the apply phase of the job jobID. The handler runs the
// real session checks.
func newApplyEnv(t *testing.T, w *claimWorld, jobID string) *sessionEnv {
	t.Helper()

	return newAuditedApplyEnv(t, w, jobID, newTestAudit())
}

// newAuditedApplyEnv is newApplyEnv with the audit log of the handler, so that
// a test reads the entries of the denials.
func newAuditedApplyEnv(t *testing.T, w *claimWorld, jobID string, log audit.Store) *sessionEnv {
	t.Helper()

	jobs := &applyJobs{sessionJobs: newSessionJobs(), unit: w.unit, operation: atomic.Pointer[string]{}}
	logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	base := &sessionClaimer{opsClaimer: nil, finished: atomic.Int64{}, outcome: atomic.Pointer[job.Outcome]{}}

	e := newEnvServing(t, openSQLite, func(s stores, o *serveOptions) {
		base.opsClaimer = &opsClaimer{ops: s.operations, released: atomic.Int64{}, mu: sync.Mutex{}, reasons: nil}
		o.claimer, o.recorder, o.jobs = &applyClaimer{sessionClaimer: base, jobID: jobID, jobs: jobs}, jobs, jobs
		o.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		o.mutate = func(cfg *runnerapi.Config) {
			cfg.Claims = w.registry
			cfg.Audit = log
		}
	})

	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	e.startOperation(pool)

	work := r.poll(2 * time.Second)
	if work == nil {
		t.Fatal("poll = 204, want the phase")
	}

	return &sessionEnv{env: e, jobs: jobs.sessionJobs, claimer: base, logs: logs, pool: pool, runner: r, work: work}
}

// wantApplyDenied starts the apply session of s and proves that the server
// answers 409 with the code want, and that nothing of the apply starts: the
// answer holds no assignment and the recorder got no call.
func wantApplyDenied(t *testing.T, s *sessionEnv, want string) []byte {
	t.Helper()

	status, body := s.sendExchange(s.newExchange(s.runner.handoff(s.work.Operation)))
	if status != http.StatusConflict {
		t.Fatalf("apply session = %d %s, want 409", status, body)
	}

	var refusal claimErrorDoc

	decode(t, body, &refusal)

	if refusal.Code != want {
		t.Fatalf("apply session answer = %s, want the code %s", body, want)
	}

	var started protocol.SessionResponse

	decode(t, body, &started)

	if started.Session != "" || started.Assignment.Job != "" {
		t.Fatalf("denied apply session = %s, want no session and no assignment", body)
	}

	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()

	if len(s.jobs.calls) != 0 {
		t.Fatalf("recorder calls after the denial = %v, want none", s.jobs.calls)
	}

	return body
}

// TestApplyDeniedWithRefusedClaim proves that a job whose claim the overlap
// refusal rejected cannot start its apply: the session layer answers 409 and
// names the blocking claim. The route runs the real session checks over the
// real claim registry.
func TestApplyDeniedWithRefusedClaim(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a", "aws_instance.b")

	refused := w.refuseOverlap(t, "aws_instance.b", "aws_instance.z")
	if refused.Code != protocol.ErrorClaimOverlap {
		t.Fatalf("refusal = %+v, want the code %s", refused, protocol.ErrorClaimOverlap)
	}

	wantBlockedJob(t, w, first.ID)

	s := newApplyEnv(t, w, "job-2")
	body := wantApplyDenied(t, s, protocol.ErrorClaimOverlap)

	if !strings.Contains(string(body), first.ID) {
		t.Fatalf("denied apply session = %s, want the blocking claim %s", body, first.ID)
	}
}

// TestStaleRunnerDeniedAfterLeaseLoss proves that a runner whose accepted claim
// ended cannot start its apply. The job holds the claim before the end, so the
// denial comes from the ended claim alone.
func TestStaleRunnerDeniedAfterLeaseLoss(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	held := w.registerClaim(t, "job-1", "aws_instance.a")

	planID := claimplantest.ManagedID("job-1")
	if err := w.registry.ApplyClaim(t.Context(), workspace.ID(w.wsID), "job-1", planID); err != nil {
		t.Fatalf("apply claim before the lease ends = %v, want nil", err)
	}

	// A claim of a job has no lease of its own: it ends with its job, which is
	// how the server ends the claim of a runner that it no longer serves.
	ended, err := w.registry.ReleaseByJob(
		t.Context(),
		w.env.fence,
		"job-1",
		workspace.ClaimEndedByJob,
		time.UnixMilli(w.clock.Load()).UTC(),
	)
	if err != nil || ended != 1 {
		t.Fatalf("release claims of the job = %d, %v; want 1 claim ended", ended, err)
	}

	if got := w.listedClaim(t, held.ID); got.State != "ended" {
		t.Fatalf("claim %s after the lease loss = %q, want ended", held.ID, got.State)
	}

	s := newApplyEnv(t, w, "job-1")
	wantApplyDenied(t, s, protocol.ErrorClaimRequired)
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

	n, err := w.registry.ReleaseByJob(t.Context(), w.env.fence, "job-1", workspace.ClaimEndedByJob, now)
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

	_, err := w.registry.ReleaseByJob(t.Context(), w.env.fence, "job-1", workspace.ClaimEndedByJob, now)
	if err != nil {
		t.Fatalf("release: %v", err)
	}

	if got := w.jobOf(t, "job-2"); got.State != job.StateBlocked {
		t.Fatalf("job after the blocker ended = %s, want blocked", got.State)
	}
}

// errBlockDown is the error of a job blocker whose store does not answer.
var errBlockDown = fmt.Errorf("%w: the job store does not answer", namespace.ErrUnavailable)

// failFirstBlocker fails the first block and passes each later block to the
// blocker that it wraps.
type failFirstBlocker struct {
	runnerapi.JobBlocker

	calls atomic.Int64
}

func (b *failFirstBlocker) Block(
	ctx context.Context, id job.ID, blockerClaimID, address string, fence namespace.Fence,
) error {
	if b.calls.Add(1) == 1 {
		return errBlockDown
	}

	return b.JobBlocker.Block(ctx, id, blockerClaimID, address, fence)
}

// TestRefusalFailsClosedWhenTheBlockFails proves that a refusal whose job the
// server could not block is not answered as a refusal: the runner gets an
// error and retries, the job is not blocked, and the retry blocks the job and
// answers the stored refusal.
func TestRefusalFailsClosedWhenTheBlockFails(t *testing.T) {
	t.Parallel()

	blocker := &failFirstBlocker{JobBlocker: nil, calls: atomic.Int64{}}
	w := newClaimWorldBlocking(t, allowAllAuthorizer{}, func(b runnerapi.JobBlocker) runnerapi.JobBlocker {
		blocker.JobBlocker = b

		return blocker
	})
	first := w.registerClaim(t, "job-1", "aws_instance.a", "aws_instance.b")

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
		registerBody(w, "job-2", "aws_instance.b"))
	if status == http.StatusConflict || status < http.StatusInternalServerError {
		t.Fatalf("refusal with a failed block = %d %s, want a server error", status, raw)
	}

	if got := w.jobOf(t, "job-2").State; got == job.StateBlocked {
		t.Fatalf("job after the failed block = %s, want not blocked", got)
	}

	retry := w.refuseOverlap(t, "aws_instance.b")
	if retry.Code != protocol.ErrorClaimOverlap || !strings.Contains(retry.Message, first.ID) {
		t.Fatalf("retry = %+v, want the refusal by %s", retry, first.ID)
	}

	wantBlockedJob(t, w, first.ID)
}

// TestRefusedClaimReadDeniedWhenTheJobIsGone proves that the read of a refused
// claim checks the job of the claim, not the workspace: a refused claim whose
// job the server cannot read is denied, also to a caller that holds every
// action on the workspace.
func TestRefusedClaimReadDeniedWhenTheJobIsGone(t *testing.T) {
	t.Parallel()

	jobs := &restoredJobs{JobReader: nil, mode: atomic.Pointer[string]{}}
	w := newClaimWorldWith(t, allowAllAuthorizer{},
		func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) {
			jobs.JobReader = cfg.Jobs
			cfg.Jobs = jobs
		})
	first := w.registerClaim(t, "job-1", "aws_instance.a")

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
		registerBody(w, "job-2", "aws_instance.a"))
	if status != http.StatusConflict {
		t.Fatalf("overlapping claim = %d %s, want 409", status, raw)
	}

	jobs.restore(restoreRemoves)

	status, raw = w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil)
	if status != http.StatusNotFound {
		t.Fatalf("list with the refused claim of a missing job = %d %s, want 404", status, raw)
	}

	if strings.Contains(string(raw), first.ID) || strings.Contains(string(raw), "aws_instance.a") {
		t.Fatalf("list answer %s names the blocker or the address", raw)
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

// deniedEntries returns the entries of log with the outcome denied and the
// action action.
func deniedEntries(t *testing.T, log *testAudit, action string) []audit.Entry {
	t.Helper()

	listing, err := log.List(t.Context(), "", audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		if e := &listing.Entries[i]; e.Action == action && e.Outcome == audit.OutcomeDenied {
			out = append(out, *e)
		}
	}

	return out
}

// TestApplyDenialAuditedAtSession proves that each denial of the apply start at
// the session layer writes one audit entry with the outcome denied, the runner
// as the actor, the job ID, the phase and the claim state or the blocking
// claim.
func TestApplyDenialAuditedAtSession(t *testing.T) {
	t.Parallel()

	t.Run("claim-overlap", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		first := w.registerClaim(t, "job-1", "aws_instance.a")
		w.refuseOverlap(t, "aws_instance.a")

		wantSessionDenialEntry(t, w, "job-2", protocol.ErrorClaimOverlap,
			[]string{"claim-overlap", first.ID, "phase 1", "claim state refused"})
	})

	t.Run("claim-required", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		wantSessionDenialEntry(t, w, "job-3", protocol.ErrorClaimRequired,
			[]string{"claim-required", "phase 1", "claim state none"})
	})
}

// wantSessionDenialEntry starts the apply session of jobID, expects the denial
// with the code, and expects one audit entry with the outcome denied, the
// runner as the actor, the job ID and each text of wants in its reason.
func wantSessionDenialEntry(t *testing.T, w *claimWorld, jobID, code string, wants []string) {
	t.Helper()

	log := newTestAudit()
	s := newAuditedApplyEnv(t, w, jobID, log)
	wantApplyDenied(t, s, code)

	entries := deniedEntries(t, log, string(job.ActionRunnerClaim))
	if len(entries) != 1 {
		t.Fatalf("denied entries = %d, want 1", len(entries))
	}

	e := entries[0]
	if e.Subject != s.runner.id || e.JobID != jobID {
		t.Fatalf("entry = %+v, want runner %s and job %s", e, s.runner.id, jobID)
	}

	for _, want := range wants {
		if !strings.Contains(e.Reason, want) {
			t.Fatalf("entry reason = %q, want it to hold %q", e.Reason, want)
		}
	}
}

// newClaimWorldAudited opens a claim world whose handler writes its entries to
// log.
func newClaimWorldAudited(t *testing.T, authz identity.Authorizer, log audit.Store) *claimWorld {
	t.Helper()

	return newClaimWorldWith(t, authz, func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) { cfg.Audit = log })
}

// downAudit is an audit log that refuses every append.
type downAudit struct {
	*testAudit
}

// Append implements audit.Store.
func (downAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, namespace.ErrUnavailable
}

// AppendServer implements audit.ServerStore.
func (downAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, namespace.ErrUnavailable
}

// TestDenialAuditFailureStillDenies proves that an audit log that does not
// answer does not turn a denial into an allow: the apply start and the read of
// a refused claim stay denied, with the same answers.
func TestDenialAuditFailureStillDenies(t *testing.T) {
	t.Parallel()

	t.Run("apply start", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		s := newAuditedApplyEnv(t, w, "job-3", downAudit{testAudit: newTestAudit()})

		wantApplyDenied(t, s, protocol.ErrorClaimRequired)
	})

	t.Run("read of a refused claim", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorldAudited(t, denyJobReadAuthorizer{}, downAudit{testAudit: newTestAudit()})
		w.registerClaim(t, "job-1", "aws_instance.a")
		w.refuseOverlap(t, "aws_instance.a")

		status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil)
		if status != http.StatusNotFound {
			t.Fatalf("list without job:read and with a failing audit log = %d %s, want 404", status, raw)
		}
	})
}

// TestRefusedClaimReadDenialAudited proves that the denied read of a refused
// claim writes one audit entry with the outcome denied, the principal, the
// workspace and the action job:read.
func TestRefusedClaimReadDenialAudited(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	w := newClaimWorldAudited(t, denyJobReadAuthorizer{}, log)
	w.registerClaim(t, "job-1", "aws_instance.a")
	w.refuseOverlap(t, "aws_instance.a")

	status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil)
	if status != http.StatusNotFound {
		t.Fatalf("list without job:read = %d %s, want 404", status, raw)
	}

	entries := deniedEntries(t, log, string(identity.ActionJobRead))
	if len(entries) != 1 {
		t.Fatalf("denied entries = %d, want 1", len(entries))
	}

	e := entries[0]
	if e.Subject != "ada" || e.Object != w.unit.String() || e.ObjectID != w.wsID || e.Namespace != w.unit.Namespace() {
		t.Fatalf("entry = %+v, want principal ada on workspace %s", e, w.wsID)
	}

	if !strings.Contains(e.Reason, "refused claim") {
		t.Fatalf("entry reason = %q, want it to name the refused claim", e.Reason)
	}
}

// TestCancelReachesTheRunner proves the heartbeat and the renewal tell a
// runner about a cancel.
func TestCancelReachesTheRunner(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s", status, body)
	}

	e.startOperation(pool)

	work := r.poll(2 * time.Second)
	if work == nil {
		t.Fatal("poll = 204, want work")
	}

	if err := e.store.operations.Cancel(t.Context(), durable.ID(work.Operation)); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	beat := r.heartbeat(
		work.Operation,
	)

	if len(beat.Cancel) != 1 || beat.Cancel[0] != work.Operation || len(beat.Lost) != 0 {
		t.Fatalf("heartbeat during a cancel = %+v, want the claim in cancel", beat)
	}

	if renewed := r.renew(work.Operation); !renewed.Canceled {
		t.Fatalf("renew during a cancel = %+v, want canceled", renewed)
	}
}

// TestTwoRunnersClaimOnePhase proves that of two runners that poll at the
// same time for one phase, exactly one gets it.
func TestTwoRunnersClaimOnePhase(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			twoRunnersClaimOnePhase(t, newEnvOn(t, b.open))
		})
	}
}

func twoRunnersClaimOnePhase(t *testing.T, e *env) {
	t.Helper()

	pool := e.createPool()
	runners := []*fakeRunner{e.newRunner("builder-1"), e.newRunner("builder-2")}

	for _, r := range runners {
		if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
			t.Fatalf("join = %d %s", status, body)
		}
	}

	e.startOperation(pool)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)

	for _, r := range runners {
		wg.Go(func() {
			if work := r.poll(500 * time.Millisecond); work != nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}

	wg.Wait()

	if wins != 1 {
		t.Fatalf("%d runners got the phase, want exactly 1", wins)
	}
}

// TestLapsedLeaseMakesThePhaseClaimable proves that a claim that lapses is
// claimable again with a new token, and that the first runner then holds
// nothing: its heartbeat reports the claim lost and its renewal is refused.
func TestLapsedLeaseMakesThePhaseClaimable(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			lapsedLeaseMakesThePhaseClaimable(t, newEnvOn(t, b.open))
		})
	}
}

func lapsedLeaseMakesThePhaseClaimable(t *testing.T, e *env) {
	t.Helper()

	pool := e.createPool()
	first, second := e.newRunner("builder-1"), e.newRunner("builder-2")

	for _, r := range []*fakeRunner{first, second} {
		if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
			t.Fatalf("join = %d %s", status, body)
		}
	}

	e.startOperation(pool)

	old := first.poll(2 * time.Second)
	if old == nil {
		t.Fatal("first poll = 204, want work")
	}

	e.lapse(old.Operation)

	taken := second.poll(2 * time.Second)
	if taken == nil || taken.Operation != old.Operation || taken.Token != old.Token+1 {
		t.Fatalf("second poll after the lease lapsed = %+v, want the same operation with token %d", taken, old.Token+1)
	}

	if beat := first.heartbeat(old.Operation); len(beat.Lost) != 1 {
		t.Fatalf("heartbeat of the first runner = %+v, want the claim lost", beat)
	}

	status, body := first.call(opPath(old.Operation, "renew"), nil)
	if status != http.StatusConflict {
		t.Fatalf("renew by the first runner = %d %s, want 409", status, body)
	}
}

// replicaRunners is the number of runners of the replica test.
const replicaRunners = 6

// pause waits for d, or until the test ends.
func pause(t *testing.T, d time.Duration) {
	t.Helper()

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-t.Context().Done():
	case <-timer.C:
	}
}

// TestReplicasClaimOnePhase proves that of several runners that poll
// several replicas of the server at the same time, exactly one gets a
// phase. The replicas are separate connection pools on one PostgreSQL
// schema, as the instances of one installation are.
func TestReplicasClaimOnePhase(t *testing.T) {
	t.Parallel()

	if os.Getenv(postgresEnv) == "" {
		t.Skipf("set %s to run the replica test", postgresEnv)
	}

	schemaURL := newSchema(t)
	first, second := openPostgresAt(t, schemaURL), openPostgresAt(t, schemaURL)

	e := newEnvOn(t, func(*testing.T) stores { return first })
	_, replica, _ := serve(
		t,
		second,
		serveOptions{
			now:      nil,
			authz:    identity.AdminOnly{},
			claimer:  nil,
			recorder: nil,
			jobs:     nil,
			logger:   nil,
			mutate:   nil,
		},
	)

	pool := e.createPool()
	servers := []*env{
		e,
		{
			t:       t,
			store:   second,
			server:  replica,
			handler: nil,
			claimer: nil,
			fence:   e.fence,
			clock:   nil,
			last:    atomic.Pointer[http.Header]{},
		},
	}

	runners := make([]*fakeRunner, 0, replicaRunners)

	for i := range replicaRunners {
		r := e.newRunner(fmt.Sprintf("builder-%d", i))
		if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
			t.Fatalf("join = %d %s", status, body)
		}

		// Half of the runners poll the other replica.
		r.e = servers[i%len(servers)]
		runners = append(runners, r)
	}

	e.startOperation(pool)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)

	for _, r := range runners {
		wg.Go(func() {
			if work := r.poll(500 * time.Millisecond); work != nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}

	wg.Wait()

	if wins != 1 {
		t.Fatalf("%d runners got the phase, want exactly 1", wins)
	}
}

// The access token routes use the namespace of the path. The pool and
// runner IDs identify rows inside that namespace, not authorization objects.
const (
	controlBase     = "/api/dustpan/v1/namespaces/acme"
	controlPools    = "/runner-pools"
	controlPoolBody = `{"name":"prod","purpose":"jobs"}`
)

type controlPolicy struct {
	allowAllAuthorizer

	deny    atomic.Pointer[identity.Action]
	members controlMembers
}

func (p *controlPolicy) Authorize(
	_ context.Context,
	principal identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	if principal.Subject != "ada" || obj != identity.NamespaceObject("acme") {
		return identity.ErrDenied
	}

	if denied := p.deny.Load(); denied != nil && action == *denied {
		return identity.ErrDenied
	}

	return nil
}

func (e *env) control(method, path, body, key string, want int) []byte {
	e.t.Helper()

	return e.controlAnswer(method, path, body, key, controlResponse{status: want, replay: nil})
}

type controlResponse struct {
	status int
	replay []string
}

func (e *env) replayControl(path, key string) {
	e.t.Helper()
	e.controlAnswer(
		http.MethodPost,
		path,
		"",
		key,
		controlResponse{status: http.StatusNoContent, replay: []string{"true"}},
	)
}

func (e *env) controlAnswer(method, path, body, key string, expected controlResponse) []byte {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal("build control request")
	}

	req.Header.Set("Authorization", "Bearer "+adminToken)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}

	want, replay := expected.status, expected.replay
	status, raw := e.send(req)
	header := e.last.Load()
	if status != want || !slices.Equal(header.Values("Idempotent-Replayed"), replay) {
		e.t.Fatalf("%s status = %d, want %d with replay header %v", method, status, want, replay)
	}

	if status == http.StatusNoContent && len(raw) != 0 {
		e.t.Fatal("unexpected response body")
	}

	if status >= http.StatusBadRequest {
		if strings.TrimSpace(string(raw)) != controlError(status, key) || header.Values("Location") != nil ||
			header.Values("ETag") != nil {
			e.t.Fatalf("unexpected error body or success header for status %d", status)
		}
	}

	return raw
}

func controlError(status int, key string) string {
	wantBody := map[int]string{
		400: `{"message":"the body is not the JSON object of this path","code":400,"errorCode":"request.body-invalid"}`,
		403: `{"message":"forbidden","code":403,"errorCode":"access.denied"}`,
		404: `{"message":"not found","code":404,"errorCode":"runner.not-found"}`,
		409: `{"message":"a runner pool with this name exists: choose another name","code":409,"errorCode":"runner.pool-exists"}`,
		422: `{"message":"this Idempotency-Key was used with another request: send a new key for a new request","code":422,"errorCode":"request.idempotency-key-reused"}`,
		500: `{"message":"internal error","code":500,"errorCode":"server.internal"}`,
	}
	if key == "pending" {
		wantBody[409] = `{"message":"the first request with this Idempotency-Key has not ended: retry later","code":409,"errorCode":"request.idempotency-key-in-progress"}`
	}
	if key == "lost" {
		wantBody[409] = `{"message":"a newer request took this Idempotency-Key before this request ended: retry later","code":409,"errorCode":"request.idempotency-key-lost"}`
	}
	if len(key) > idempotency.MaxKeyLength {
		wantBody[400] = `{"message":"the Idempotency-Key must have 1 to 255 printable ASCII characters","code":400,"errorCode":"request.idempotency-key-invalid"}`
	}
	return wantBody[status]
}

func (e *env) controlAudit() []audit.Entry {
	e.t.Helper()

	list, err := e.store.audit.List(e.t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || list.More {
		e.t.Fatal("cannot read the full control audit log")
	}

	return list.Entries
}

func checkControlDenial(t *testing.T, log *testAudit, ns namespace.Name, action identity.Action, pattern string) {
	t.Helper()

	list, err := log.List(t.Context(), "", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || len(list.Entries) != 1 {
		t.Fatalf("refusal entries = %d, want one", len(list.Entries))
	}

	entry := list.Entries[0]
	if entry.Subject != "ada" || entry.Namespace != ns || entry.Object != identity.NamespaceObject(ns).String() ||
		entry.Action != string(action) || entry.Outcome != audit.OutcomeDenied ||
		entry.Reason != "denied by policy on "+pattern {
		t.Fatalf("wrong refusal for %s on %s", action, pattern)
	}
}

func controlTime() time.Time { return time.Unix(1_750_000_000, 0).UTC() }

func newControlEnv(
	t *testing.T,
	open func(*testing.T) stores,
	now func() time.Time,
) (*env, *controlPolicy, *testAudit) {
	t.Helper()
	var policy controlPolicy
	log := newTestAudit()
	e := newEnvServing(t, open, func(_ stores, opts *serveOptions) {
		opts.now, opts.authz = now, &policy
		opts.mutate = func(cfg *runnerapi.Config) {
			cfg.Audit = log
			policy.members.MemberStore = cfg.Members
			cfg.Members = &policy.members
		}
	})
	return e, &policy, log
}

func TestRunnerControlAuthorization(t *testing.T) {
	t.Parallel()

	const (
		base   = "/api/dustpan/v1/namespaces/{namespace}"
		tokens = controlPools + "/{pool}/join-tokens"
		member = "/runners/{runner}"
		read   = identity.ActionNamespaceReadRunners
		manage = identity.ActionNamespaceManageRunners
	)

	for _, b := range backends() {
		for _, tc := range []struct {
			method, path, body string
			deny               identity.Action
			status             int
		}{
			{"GET", controlPools, "", identity.ActionNamespaceRead, 404},
			{"GET", controlPools, "", read, 403},
			{"GET", controlPools + "/{pool}", "", read, 403},
			{"POST", controlPools, `{"name":"other","purpose":"jobs"}`, manage, 403},
			{"POST", tokens, "", manage, 403},
			{"GET", tokens, "", read, 403},
			{"POST", tokens + "/{id}/revoke", "", manage, 403},
			{"GET", controlPools + "/{pool}/runners", "", read, 403},
			{"POST", member + "/drain", "", manage, 403},
			{"POST", member + "/retire", "", manage, 403},
			{"POST", member + "/retire", "", identity.ActionNamespaceRead, 404},
		} {
			t.Run(b.name+"/"+tc.method+tc.path+"/"+string(tc.deny), func(t *testing.T) {
				t.Parallel()

				e, policy, log := newControlEnv(t, b.open, controlTime)
				pool := e.createPool()
				r := e.newRunner("builder")
				if status, _ := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
					t.Fatalf("join status = %d", status)
				}

				_ = e.joinToken(pool)
				before := e.controlState(pool, r.id)
				unused := slices.IndexFunc(
					before.tokens,
					func(tok runner.JoinToken) bool { return tok.UsedAt.IsZero() },
				)
				if unused < 0 {
					t.Fatal("missing unused token")
				}

				path := strings.NewReplacer("{pool}", pool, "{id}", before.tokens[unused].ID, "{runner}", r.id).
					Replace(tc.path)
				policy.deny.Store(&tc.deny)
				e.control(tc.method, controlBase+path, tc.body, "private-request-key", tc.status)
				checkControlDenial(t, log, "acme", tc.deny, tc.method+" "+base+tc.path)
				if !reflect.DeepEqual(before, e.controlState(pool, r.id)) {
					t.Fatal("refusal changed the pool, tokens, runner or stored audit")
				}
			})
		}
	}
}

type controlState struct {
	pools   []runner.Pool
	tokens  []runner.JoinToken
	member  runner.Runner
	entries int
}

func (e *env) controlState(pool, id string) controlState {
	e.t.Helper()

	pools, poolErr := e.store.runners.Pools(e.t.Context(), "acme")
	tokens, tokenErr := e.store.runners.JoinTokens(e.t.Context(), pool)
	member, runnerErr := e.store.runners.Runner(e.t.Context(), id)
	if poolErr != nil || tokenErr != nil || runnerErr != nil {
		e.t.Fatal("cannot read runner control state")
	}

	return controlState{pools: pools, tokens: tokens, member: member, entries: len(e.controlAudit())}
}

func TestRunnerControlRepeatedKey(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			var offset atomic.Int64
			e, policy, log := newControlEnv(
				t,
				b.open,
				func() time.Time { return controlTime().Add(time.Duration(offset.Load())) },
			)

			pool := e.checkPoolRequests(policy)
			read, manage := identity.ActionNamespaceReadRunners, identity.ActionNamespaceManageRunners
			policy.deny.Store(&read)
			r := e.newRunner("builder")
			if status, _ := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
				t.Fatalf("join status = %d", status)
			}

			retire := func(status int) {
				e.control(http.MethodPost, controlBase+"/runners/"+r.id+"/retire", "", "retire-builder", status)
			}
			retire(http.StatusNoContent)
			first := e.controlState(pool, r.id)
			if !first.member.RetiredAt.Equal(controlTime()) {
				t.Fatal("first retire did not set the retirement time")
			}
			e.checkControlEvent(4, runner.EventRunnerRetired)

			// A fresh key on a retired runner also has a replayable answer.
			offset.Store(int64(time.Minute))
			path := controlBase + "/runners/" + r.id + "/retire"
			e.replayControl(path, "retire-builder")
			e.control(http.MethodPost, path, "", "other-key", http.StatusNoContent)
			e.replayControl(path, "other-key")
			e.control(http.MethodPost, path, "different", "retire-builder", http.StatusUnprocessableEntity)
			policy.deny.Store(&manage)
			policy.members.reads.Store(0)
			retire(http.StatusForbidden)
			if policy.members.reads.Load() != 0 {
				t.Fatal("denied retire read the runner")
			}
			checkControlDenial(
				t,
				log,
				"acme",
				manage,
				"POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/retire",
			)
			if !reflect.DeepEqual(first, e.controlState(pool, r.id)) {
				t.Fatal("repeated retire changed the runner or audit log")
			}
		})
	}
}

func TestRunnerControlDrainReplay(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkRunnerDrainReplay(t, b)
		})
	}
}

func checkRunnerDrainReplay(t *testing.T, b backend) {
	t.Helper()
	var offset atomic.Int64
	e, policy, log := newControlEnv(
		t,
		b.open,
		func() time.Time { return controlTime().Add(time.Duration(offset.Load())) },
	)
	pool := e.createPool()
	rn := e.newRunner("builder")
	if status, _ := rn.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatal("join failed")
	}
	base := controlBase + "/runners/" + rn.id
	path := base + "/drain"
	const key = "same-key"
	const undo = `{"draining":false}`
	before := e.controlState(pool, rn.id)
	e.control(http.MethodPost, path, "", strings.Repeat("x", 256), http.StatusBadRequest)
	e.control(http.MethodPost, path, `{"canary":true}`, key, http.StatusBadRequest)
	if !reflect.DeepEqual(before, e.controlState(pool, rn.id)) {
		t.Fatal("invalid request changed state")
	}
	e.control(http.MethodPost, path, "", key, http.StatusNoContent)
	e.checkControlEvent(before.entries+1, runner.EventRunnerDrained)
	e.control(http.MethodPost, path, undo, "", http.StatusNoContent)
	after := e.controlState(pool, rn.id)
	if after.member.Draining || after.entries != before.entries+2 {
		t.Fatal("unkeyed drain reversal failed")
	}
	e.replayControl(path, key)
	e.control(http.MethodPost, path, undo, key, http.StatusUnprocessableEntity)
	manage := identity.ActionNamespaceManageRunners
	policy.deny.Store(&manage)
	policy.members.reads.Store(0)
	e.control(http.MethodPost, path, "", key, http.StatusForbidden)
	if policy.members.reads.Load() != 0 {
		t.Fatal("denied drain read the runner")
	}
	checkControlDenial(
		t,
		log,
		"acme",
		manage,
		"POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/drain",
	)
	if !reflect.DeepEqual(after, e.controlState(pool, rn.id)) {
		t.Fatal("retry changed runner or audit")
	}
	policy.deny.Store(nil)
	offset.Store(int64(25 * time.Hour))
	e.control(http.MethodPost, path, "", key, http.StatusNoContent)
	if !e.controlState(pool, rn.id).member.Draining {
		t.Fatal("expired key did not run")
	}
	e.control(http.MethodPost, base+"/retire", "", key, http.StatusNoContent)
	e.checkControlEvent(after.entries+2, runner.EventRunnerRetired)
}

// Drop the first reservation before the write. Only the transaction that
// appends the audit entry can prevent the effect from committing.
type lostReservation struct {
	idempotency.Store

	drop atomic.Bool
}

func (s *lostReservation) Begin(
	ctx context.Context,
	ref idempotency.Ref,
	material []byte,
	now time.Time,
	opts ...idempotency.BeginOption,
) (idempotency.Result, error) {
	result, err := s.Store.Begin(ctx, ref, material, now, opts...)
	if err == nil && ref.Key == "pending" && result.Outcome == idempotency.Started {
		return s.Store.Begin(ctx, ref, material, now, opts...)
	}
	if err == nil && s.drop.Swap(false) {
		err = s.Abandon(ctx, ref, result.Token)
	}
	return result, err
}

func TestRunnerControlLostReservation(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkRunnerLostReservation(t, b)
		})
	}
}

func checkRunnerLostReservation(t *testing.T, b backend) {
	t.Helper()
	var records lostReservation
	e, _, _ := newControlEnv(t, func(t *testing.T) stores {
		t.Helper()
		s := b.open(t)
		records.Store = s.records
		s.records = &records
		return s
	}, controlTime)
	pool := e.createPool()
	rn := e.newRunner("builder")
	if status, _ := rn.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatal("join failed")
	}
	for _, action := range []string{"drain", "retire"} {
		path := controlBase + "/runners/" + rn.id + "/" + action
		before := e.controlState(pool, rn.id)
		e.control(http.MethodPost, path, "", "pending", http.StatusConflict)
		if !reflect.DeepEqual(before, e.controlState(pool, rn.id)) {
			t.Fatal("pending request changed state")
		}
		records.drop.Store(true)
		e.control(http.MethodPost, path, "", "lost", http.StatusConflict)
		if !reflect.DeepEqual(before, e.controlState(pool, rn.id)) {
			t.Fatal("lost reservation committed a change")
		}
		e.control(http.MethodPost, path, "", "lost", http.StatusNoContent)
		e.replayControl(path, "lost")
		if e.controlState(pool, rn.id).entries != before.entries+1 {
			t.Fatal("wrong audit count after retry")
		}
	}
}

type controlPool struct {
	ID string `json:"id"`
}

func (e *env) checkPoolRequests(policy *controlPolicy) string {
	t := e.t
	t.Helper()
	read, manage := identity.ActionNamespaceReadRunners, identity.ActionNamespaceManageRunners
	policy.deny.Store(&read)
	create := func(status int) []byte {
		return e.control(http.MethodPost, controlBase+controlPools, controlPoolBody, "create-prod", status)
	}
	e.control(
		http.MethodPost,
		controlBase+controlPools,
		`{"name":"private-input","purpose":"jobs","extra":true}`,
		"create-prod",
		http.StatusBadRequest,
	)
	if len(e.controlAudit()) != 0 {
		t.Fatal("malformed pool request wrote a success entry")
	}

	var pool controlPool
	decode(t, create(http.StatusCreated), &pool)

	e.controlAnswer(http.MethodPost, controlBase+controlPools, controlPoolBody, "create-prod",
		controlResponse{status: http.StatusCreated, replay: []string{"true"}})
	e.control(http.MethodPost, controlBase+controlPools, controlPoolBody, "create-prod-again", http.StatusConflict)

	pools, err := e.store.runners.Pools(t.Context(), "acme")
	if err != nil || len(pools) != 1 || pools[0].ID != pool.ID || pool.ID == "" || pools[0].Name != "prod" {
		t.Fatal("duplicate create did not preserve the original pool")
	}
	e.checkControlEvent(1, runner.EventPoolCreated)

	policy.deny.Store(&manage)
	raw := e.control(http.MethodGet, controlBase+controlPools, "", "", http.StatusOK)
	var list struct {
		Pools []controlPool `json:"pools"`
	}
	decode(t, raw, &list)
	if len(list.Pools) != 1 || list.Pools[0].ID != pool.ID {
		t.Fatal("read returned the wrong pool")
	}

	return pool.ID
}

func (e *env) checkControlEvent(count int, event runner.Event) {
	e.t.Helper()

	entries := e.controlAudit()
	if len(entries) != count {
		e.t.Fatalf("stored audit entries = %d, want %d", len(entries), count)
	}
	entry := entries[0]
	hasEvent := slices.ContainsFunc(entry.Changes, func(c audit.Change) bool {
		return c.Key == "event" && c.New == string(event)
	})
	if entry.Subject != "ada" || entry.Namespace != "acme" || entry.Outcome != audit.OutcomeSuccess ||
		entry.Action != string(identity.ActionNamespaceManageRunners) || !hasEvent {
		e.t.Fatalf("wrong audit entry for %s", event)
	}
}

// A failed read returns a usable row to catch a caller that ignores the error.
type controlMembers struct {
	runner.MemberStore

	fault atomic.Int32
	reads atomic.Int32
}

func (m *controlMembers) Runner(ctx context.Context, id string) (runner.Runner, error) {
	m.reads.Add(1)
	row, err := m.MemberStore.Runner(ctx, id)
	switch m.fault.Load() {
	case 1:
		row.Namespace = "other"
	case 2:
		row.ID = "other"
	case 0:
		return row, err
	default:
		return row, errUnused
	}
	return row, err
}

type controlCaller struct {
	other atomic.Bool
}

func (c *controlCaller) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := (adminAuthenticator{}).AuthenticateToken(ctx, token)
	if err == nil && c.other.Load() {
		p.Subject = "bea"
		p.DisplayName = "bea"
	}
	return p, err
}

func TestRunnerControlLookup(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkRunnerLookup(t, b)
		})
	}
}

func checkRunnerLookup(t *testing.T, b backend) {
	t.Helper()
	var members controlMembers
	var caller controlCaller
	e := newEnvServing(t, b.open, func(_ stores, opts *serveOptions) {
		opts.now = controlTime
		opts.mutate = func(cfg *runnerapi.Config) {
			members.MemberStore = cfg.Members
			cfg.Members = &members
			cfg.Authenticator = &caller
		}
	})
	pool := e.createPool()
	rn := e.newRunner("builder")
	if status, _ := rn.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatal("join failed")
	}
	for _, action := range []string{"drain", "retire"} {
		path := controlBase + "/runners/" + rn.id + "/" + action
		e.control(http.MethodPost, path, "", "local", http.StatusNoContent)
		caller.other.Store(true)
		e.control(http.MethodPost, path, "", "local", http.StatusNoContent)
		e.replayControl(path, "local")
		caller.other.Store(false)
		before := e.controlState(pool, rn.id)
		for _, tc := range []struct {
			fault int32
			want  int
		}{
			{1, http.StatusNotFound}, {2, http.StatusNotFound}, {3, http.StatusInternalServerError},
		} {
			members.fault.Store(tc.fault)
			e.control(http.MethodPost, path, "", "", tc.want)
			e.control(http.MethodPost, path, "", "local", tc.want)
			if !reflect.DeepEqual(before, e.controlState(pool, rn.id)) {
				t.Fatal("failed lookup changed state")
			}
		}
		members.fault.Store(0)
	}
}

func TestRunnerControlOtherNamespace(t *testing.T) {
	t.Parallel()

	e, _, log := newControlEnv(t, openSQLite, controlTime)
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           controlTime(),
		Name:                "other",
		PrimaryInstallation: installationName,
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := e.store.namespaces.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal("create second namespace")
	}
	e.control(
		http.MethodPost,
		"/api/dustpan/v1/namespaces/other/runner-pools",
		controlPoolBody,
		"other-pool",
		http.StatusNotFound,
	)
	checkControlDenial(
		t,
		log,
		"other",
		identity.ActionNamespaceRead,
		"POST /api/dustpan/v1/namespaces/{namespace}/runner-pools",
	)
	for _, name := range []namespace.Name{"acme", "other"} {
		pools, err := e.store.runners.Pools(t.Context(), name)
		if err != nil || len(pools) != 0 {
			t.Fatal("expected two empty namespaces")
		}
	}
}
