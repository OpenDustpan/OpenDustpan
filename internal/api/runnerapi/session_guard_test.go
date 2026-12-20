package runnerapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// replica serves a second handler over the same stores, with the dependencies
// that mutate changes. The session of s is valid on it, because the store is
// the same. It returns the URL of the replica.
func (s *sessionEnv) replica(mutate func(cfg *runnerapi.Config)) string {
	s.t.Helper()

	_, srv, _ := serve(s.t, s.store, serveOptions{
		now: s.clock.now, authz: identity.AdminOnly{}, claimer: s.claimer, recorder: s.jobs, jobs: s.jobs,
		logger: nil, mutate: mutate,
	})

	return srv.URL
}

// via returns the call c, sent to the server at url.
func via(c lcall, url string) lcall {
	c.server = url

	return c
}

// doctoredOps is the durable store with a change to the operation that Get
// returns. It makes the state in which the session layer of the store says
// that the claim is live and the operation disagrees.
type doctoredOps struct {
	durable.Store

	change func(op *durable.Operation) error
}

func (d doctoredOps) Get(ctx context.Context, id durable.ID) (durable.Operation, error) {
	op, err := d.Store.Get(ctx, id)
	if err != nil {
		return durable.Operation{}, fmt.Errorf("get: %w", err)
	}

	if changeErr := d.change(&op); changeErr != nil {
		return durable.Operation{}, changeErr
	}

	return op, nil
}

// fixedLookup is the session store with a claim lookup that finds every claim.
// With doctoredOps it removes the check of the store that also refuses a claim
// that the session does not hold, so that a case proves the check of the
// handler alone.
type fixedLookup struct {
	runner.SessionStore
}

func (fixedLookup) LookupClaim(context.Context, durable.Claim) (runner.ClaimRecord, error) {
	return runner.ClaimRecord{Job: phaseKey, Phase: 0, ClaimedAt: time.Time{}, HasSession: true}, nil
}

// TestSessionRefusesAnOperationThatDisagrees proves the checks of the handler
// on the operation of the session: the owner, the token and the state of the
// operation must be those of the session. Each case runs where the session
// layer of the store still says that the claim is live, so only these checks
// stop the request.
func TestSessionRefusesAnOperationThatDisagrees(t *testing.T) {
	t.Parallel()

	changes := []struct {
		name   string
		change func(op *durable.Operation) error
	}{
		{"another owner", func(op *durable.Operation) error { op.Claim.Owner = "rn-another"; return nil }},
		{"another claim token", func(op *durable.Operation) error { op.Claim.Token++; return nil }},
		{"an operation that is not running", func(op *durable.Operation) error {
			op.State = durable.StateSucceeded

			return nil
		}},
		{"an operation that is gone", func(*durable.Operation) error { return durable.ErrNotFound }},
	}

	for _, b := range wiringBackends() {
		for _, rt := range sessionRoutes() {
			for _, ch := range changes {
				t.Run(b.name+"/"+rt.name+"/"+ch.name, func(t *testing.T) {
					t.Parallel()

					s := newSessionEnv(t, b)
					l := s.launch()

					url := s.replica(func(cfg *runnerapi.Config) {
						cfg.Operations = doctoredOps{Store: cfg.Operations, change: ch.change}
						cfg.Handoffs = fixedLookup{SessionStore: cfg.Handoffs}
					})

					l.expect(t, "request", via(rt.build(l), url), http.StatusConflict, protocol.ErrorClaimLost)
					s.checkUntouched(t)
				})
			}
		}
	}
}

// checkUntouched fails when a request reached the recorder or finished the
// phase.
func (s *sessionEnv) checkUntouched(t *testing.T) {
	t.Helper()

	if got := s.jobs.called(); len(got) != 0 {
		t.Fatalf("a refused request reached the recorder: %v", got)
	}

	if n := s.claimer.finished.Load(); n != 0 {
		t.Fatalf("a refused request finished the phase %d times", n)
	}
}

// TestSessionFailsClosedWithoutADependency proves that a server without the
// recorder, the claimer, the durable operations or the job reader refuses the
// routes that need it with not-found, and does not panic.
func TestSessionFailsClosedWithoutADependency(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(cfg *runnerapi.Config)
		// refused lists the routes that must answer not-found.
		refused []string
	}{
		{
			name:    "no recorder",
			mutate:  func(cfg *runnerapi.Config) { cfg.Recorder = nil },
			refused: []string{"step begin", "step end", "log"},
		},
		{
			name:    "no claimer",
			mutate:  func(cfg *runnerapi.Config) { cfg.Claimer = nil },
			refused: []string{"finish"},
		},
		{
			name:    "no durable operations",
			mutate:  func(cfg *runnerapi.Config) { cfg.Operations = nil },
			refused: []string{"renew", "step begin", "step end", "log", "finish"},
		},
		{
			// The finish cannot read the phase kind without the job reader, so it
			// cannot check the claim of an apply phase and must deny.
			name: "no job reader",
			mutate: func(cfg *runnerapi.Config) {
				cfg.Jobs, cfg.Recorder, cfg.Plans, cfg.Artifacts, cfg.JobTokens = nil, nil, nil, nil, nil
			},
			refused: []string{"step begin", "step end", "log", "finish"},
		},
	}

	for _, b := range wiringBackends() {
		for _, tc := range tests {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, b)
				l := s.launch()
				url := s.replica(tc.mutate)

				for _, rt := range sessionRoutes() {
					if !slices.Contains(tc.refused, rt.name) {
						continue
					}

					l.expect(t, rt.name, via(rt.build(l), url), http.StatusNotFound, protocol.ErrorNotFound)
				}

				s.checkUntouched(t)
			})
		}
	}
}

// TestOpenSessionFailsClosedWithoutADependency proves that an exchange on a
// server without the job reader or the durable operations answers not-found
// and does not use the handoff token: the same token still opens a session on
// a server that has them.
func TestOpenSessionFailsClosedWithoutADependency(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(cfg *runnerapi.Config)
	}{
		{"no job reader", func(cfg *runnerapi.Config) { cfg.Jobs, cfg.Recorder = nil, nil }},
		{"no durable operations", func(cfg *runnerapi.Config) { cfg.Operations = nil }},
	}

	for _, b := range wiringBackends() {
		for _, tc := range tests {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, b)
				url := s.replica(tc.mutate)
				x := s.newExchange(s.runner.handoff(s.work.Operation))

				status, body := s.exchangeAt(url, x)
				if status != http.StatusNotFound || errorCode(t, body) != protocol.ErrorNotFound {
					t.Fatalf("exchange = %d %s, want 404 not-found", status, body)
				}

				x.nonce = newNonce(t)

				if status, body = s.sendExchange(x); status != http.StatusOK {
					t.Fatalf("exchange with the same token on a full server = %d %s, want 200", status, body)
				}
			})
		}
	}
}

// fakeSweeps claims the sweeps of a pool through the durable store.
type fakeSweeps struct {
	ops durable.Store
	// report, when set, is what Report does with the body.
	report func(r io.Reader) error
}

var _ runner.SweepClaimer = fakeSweeps{ops: nil, report: nil}

func (f fakeSweeps) Claim(ctx context.Context, req durable.ClaimRequest) (runner.SweepClaim, error) {
	op, err := f.ops.Claim(ctx, req)
	if err != nil {
		return runner.SweepClaim{}, fmt.Errorf("claim: %w", err)
	}

	return runner.SweepClaim{
		Claim: op.Claim, Fence: namespace.Fence{Namespace: "acme", FailoverVersion: 1},
		Work: runner.Work{
			Operation: string(op.ID), Token: op.Claim.Token, ExpiresAt: op.Claim.ExpiresAt, Lease: req.Lease, Job: "",
			Phase: 0, Sweep: "sweep-1", Image: "", ServiceAccount: "", UntrustedPreview: false, Deadline: time.Minute,
			Grace: time.Minute,
		},
	}, nil
}

func (fakeSweeps) Renew(context.Context, durable.Claim, namespace.Fence, time.Duration) (durable.Claim, error) {
	return durable.Claim{}, errUnused
}

func (fakeSweeps) Release(context.Context, durable.Claim, namespace.Fence) error { return errUnused }

func (f fakeSweeps) Report(_ context.Context, _ durable.Claim, _ namespace.Fence, r io.Reader) error {
	if f.report == nil {
		return errUnused
	}

	return f.report(r)
}

// newSweepEnv joins a runner to a pool for sweeps and claims one sweep for it.
func newSweepEnv(t *testing.T, b backend) *sessionEnv {
	t.Helper()

	s, _ := newSweepEnvWith(t, b, nil)

	return s
}

// newSweepEnvWith is newSweepEnv with the report function of the sweep claimer.
// It returns the audit log of the handler too.
func newSweepEnvWith(t *testing.T, b backend, report func(r io.Reader) error) (*sessionEnv, *testAudit) {
	t.Helper()

	var written *testAudit

	jobs := newSessionJobs()
	logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	claimer := &sessionClaimer{opsClaimer: nil, finished: atomic.Int64{}, outcome: atomic.Pointer[job.Outcome]{}}

	e := newEnvServing(t, b.open, func(s stores, o *serveOptions) {
		claimer.opsClaimer = &opsClaimer{ops: s.operations, released: atomic.Int64{}, mu: sync.Mutex{}, reasons: nil}
		o.claimer, o.recorder, o.jobs = claimer, jobs, jobs
		o.mutate = func(cfg *runnerapi.Config) {
			cfg.Sweeps = fakeSweeps{ops: s.operations, report: report}

			if a, ok := cfg.Audit.(*testAudit); ok {
				written = a
			}
		}
	})

	status, body := e.admin("/api/dustpan/v1/namespaces/acme/runner-pools",
		map[string]any{"name": "scan", "purpose": "sweeps"})
	if status != http.StatusCreated {
		t.Fatalf("create pool = %d %s, want 201", status, body)
	}

	var pool struct {
		ID string `json:"id"`
	}

	decode(t, body, &pool)

	r := e.newRunner("scanner-1")
	if status, body = r.join(pool.ID, e.joinToken(pool.ID)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	_, _, err := e.store.operations.Start(t.Context(), durable.StartRequest{
		Key: "sweep-1", Kind: runner.SweepKind(pool.ID), Version: 0, Input: nil,
	})
	if err != nil {
		t.Fatalf("start sweep: %v", err)
	}

	work := r.poll(2 * time.Second)
	if work == nil || work.Sweep != "sweep-1" {
		t.Fatalf("poll = %+v, want the sweep", work)
	}

	if written == nil {
		t.Fatal("the handler has no test audit log")
	}

	return &sessionEnv{env: e, jobs: jobs, claimer: claimer, logs: logs, pool: pool.ID, runner: r, work: work}, written
}

// checkSweepFinish proves the answer of a finish of a sweep session: 400 with
// the code runner.sweep-no-finish and the message that a sweep has no finish,
// and no write reaches the recorder or the claimer.
func checkSweepFinish(t *testing.T, s *sessionEnv, l *launcher, rt sessionRoute) {
	t.Helper()

	status, body := l.do(rt.build(l))
	if status != http.StatusBadRequest || errorCode(t, body) != "runner.sweep-no-finish" ||
		errorMessage(t, body) != "a sweep has no finish" {
		t.Fatalf(
			"finish of a sweep = %d %s, want 400 runner.sweep-no-finish with a sweep has no finish",
			status, body,
		)
	}

	s.checkUntouched(t)
}

// TestSweepSessionHasNoSteps proves the check of the sweep claim: a session of
// a sweep renews its claim, and every route that writes the record of a job
// phase refuses it before the recorder or the claimer.
func TestSweepSessionHasNoSteps(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, rt := range sessionRoutes() {
			t.Run(b.name+"/"+rt.name, func(t *testing.T) {
				t.Parallel()

				s := newSweepEnv(t, b)
				l := s.launchSweep()

				if rt.name == "renew" {
					l.expect(t, "renew", rt.build(l), http.StatusOK, "")

					return
				}

				if rt.name == "finish" {
					checkSweepFinish(t, s, l, rt)

					return
				}

				l.expect(t, rt.name, rt.build(l), http.StatusBadRequest, protocol.ErrorInvalid)
				s.checkUntouched(t)
			})
		}
	}
}

// TestSweepExchangeSucceeds proves that the exchange of a sweep claim
// answers a session with the sweep assignment.
func TestSweepExchangeSucceeds(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSweepEnv(t, b)
			x := s.newExchange(s.runner.handoff(s.work.Operation))

			status, body := s.sendExchange(x)
			if status != http.StatusOK {
				t.Fatalf("exchange of a sweep = %d %s, want 200", status, body)
			}

			var resp protocol.SessionResponse
			if err := json.Unmarshal(body, &resp); err != nil {
				t.Fatalf("decode: %v", err)
			}

			if resp.Session == "" || resp.Assignment.Sweep == "" {
				t.Fatalf("sweep session missing session or sweep: %+v", resp)
			}
		})
	}
}

// launchSweep opens the session of the claim via the exchange route.
func (s *sessionEnv) launchSweep() *launcher {
	s.t.Helper()

	x := s.newExchange(s.runner.handoff(s.work.Operation))

	status, body := s.sendExchange(x)
	if status != http.StatusOK {
		s.t.Fatalf("exchange = %d %s", status, body)
	}

	var resp protocol.SessionResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		s.t.Fatalf("decode: %v", err)
	}

	return &launcher{e: s, id: resp.Session, pub: x.pub, priv: x.priv}
}

// TestNewHandlerRefusesARecorderWithoutAJobReader proves that a server with a
// recorder and no job reader does not start: the integrity check of a step end
// would have no job to read.
func TestNewHandlerRefusesARecorderWithoutAJobReader(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			cfg, _ := configFor(t, b.open(t), serveOptions{
				now: time.Now, authz: identity.AdminOnly{}, claimer: nil, recorder: newSessionJobs(),
				jobs: newSessionJobs(), logger: nil, mutate: nil,
			})
			cfg.Jobs = nil

			_, err := runnerapi.NewHandler(cfg)
			if !errors.Is(err, runnerapi.ErrMissingDependency) {
				t.Fatalf("NewHandler error = %v, want ErrMissingDependency", err)
			}
		})
	}
}

// TestNewHandlerRefusesASessionStoreWithoutTheTokenCheck proves the check of
// validate: a session store without the handoff token check does not start a
// server, and the error is the one of validate. Without the check of
// validate, the error is the one of the second check in NewHandler and the
// test fails.
func TestNewHandlerRefusesASessionStoreWithoutTheTokenCheck(t *testing.T) {
	t.Parallel()

	cfg, _ := configFor(t, wiringBackends()[0].open(t), serveOptions{
		now: time.Now, authz: identity.AdminOnly{}, claimer: nil, recorder: nil,
		jobs: nil, logger: nil, mutate: nil,
	})
	cfg.Handoffs = struct{ runner.SessionStore }{SessionStore: cfg.Handoffs}

	h, err := runnerapi.NewHandler(cfg)
	if h != nil || !errors.Is(err, runnerapi.ErrMissingDependency) ||
		!strings.Contains(err.Error(), "runner session store with a handoff token check") {
		t.Fatalf("NewHandler = %v, %v; want no handler and ErrMissingDependency of the session store from validate",
			h, err)
	}
}

// TestHandoffCheckOfRefusesAStoreWithoutTheCheck proves the second check in
// NewHandler alone, without validate: a session store without the handoff
// token check gives ErrMissingDependency, and a store with it gives no error.
func TestHandoffCheckOfRefusesAStoreWithoutTheCheck(t *testing.T) {
	t.Parallel()

	cfg, _ := configFor(t, wiringBackends()[0].open(t), serveOptions{
		now: time.Now, authz: identity.AdminOnly{}, claimer: nil, recorder: nil,
		jobs: nil, logger: nil, mutate: nil,
	})

	if err := runnerapi.HandoffCheckOf(cfg.Handoffs); err != nil {
		t.Fatalf("HandoffCheckOf of the store = %v, want nil", err)
	}

	hidden := struct{ runner.SessionStore }{SessionStore: cfg.Handoffs}
	if err := runnerapi.HandoffCheckOf(hidden); !errors.Is(err, runnerapi.ErrMissingDependency) {
		t.Fatalf("HandoffCheckOf of a store without the check = %v, want ErrMissingDependency", err)
	}
}

// isError reports whether err wraps target.
func isError(err, target error) bool {
	return errors.Is(err, target)
}

// TestNewHandlerRefusesNoAuditStore proves the check of the audit store in
// validate: a server with no audit store does not start, and the error is the
// one of validate. The refusal recorder refuses a nil store with
// refusal.ErrNoStore, so without the check of validate the error wraps
// refusal.ErrNoStore and the test fails.
func TestNewHandlerRefusesNoAuditStore(t *testing.T) {
	t.Parallel()

	cfg, _ := configFor(t, wiringBackends()[0].open(t), serveOptions{
		now: time.Now, authz: identity.AdminOnly{}, claimer: nil, recorder: nil,
		jobs: nil, logger: nil, mutate: nil,
	})
	cfg.Audit = nil

	h, err := runnerapi.NewHandler(cfg)
	if h != nil || !errors.Is(err, runnerapi.ErrMissingDependency) || errors.Is(err, refusal.ErrNoStore) ||
		!strings.Contains(err.Error(), "audit store") {
		t.Fatalf("NewHandler = %v, %v; want no handler and ErrMissingDependency of the audit store from validate",
			h, err)
	}
}

// TestDenialsRefusesNoAuditStore proves the check after refusal.New alone: the
// call skips validate, and a nil audit store gives ErrMissingDependency that
// wraps refusal.ErrNoStore. With the check removed, the call returns no error.
func TestDenialsRefusesNoAuditStore(t *testing.T) {
	t.Parallel()

	cfg, _ := configFor(t, wiringBackends()[0].open(t), serveOptions{
		now: time.Now, authz: identity.AdminOnly{}, claimer: nil, recorder: nil,
		jobs: nil, logger: nil, mutate: nil,
	})
	cfg.Audit = nil

	err := runnerapi.Denials(cfg)
	if !errors.Is(err, runnerapi.ErrMissingDependency) || !errors.Is(err, refusal.ErrNoStore) {
		t.Fatalf("denials = %v, want ErrMissingDependency that wraps refusal.ErrNoStore", err)
	}
}

// TestJobPhaseRefusesWithoutAJobReader proves the second layer, alone: the
// handler has every dependency of the claim, and the claim is live, so the
// phase resolves. With only the job reader cleared, the same call answers
// not-found with the text of this check, before it reads the claim. The control
// call shows that nothing else makes the second call fail: without the check,
// the second call resolves the phase too.
func TestJobPhaseRefusesWithoutAJobReader(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			s.launch()

			sess := runner.Session{
				ID:        "",
				Kind:      runner.SessionKindLauncher,
				Operation: s.work.Operation,
				Token:     s.work.Token,
				Runner:    s.runner.id,
				Key:       runner.Key{Public: nil, CreatedAt: time.Time{}},
				CreatedAt: time.Time{},
				StepUser:  nil,
			}

			if err := runnerapi.JobPhaseOf(t.Context(), s.handler, sess); err != nil {
				t.Fatalf("jobPhaseOf with the job reader = %v, want the live phase", err)
			}

			err := runnerapi.JobPhaseWithoutReader(t.Context(), s.handler, sess)
			if !errors.Is(err, runner.ErrNotFound) || !strings.Contains(err.Error(), "records no steps") {
				t.Fatalf("jobPhaseOf without the job reader = %v, want not-found with \"records no steps\"", err)
			}
		})
	}
}

// phaseLookup is the session store with a claim lookup that names the phase
// index phase of the job of the tests, whatever the stored claim says.
type phaseLookup struct {
	runner.SessionStore

	phase int
}

func (p phaseLookup) LookupClaim(context.Context, durable.Claim) (runner.ClaimRecord, error) {
	return runner.ClaimRecord{Job: phaseKey, Phase: p.phase, ClaimedAt: time.Time{}, HasSession: true}, nil
}

// TestJobPhaseBoundsRefused proves the bounds check of jobPhaseOf: a phase
// index below zero or above the last phase of the job is refused with a client
// error on the step, log and finish routes, and nothing reaches the recorder.
// The job has one phase, so the index 1 is above the last.
func TestJobPhaseBoundsRefused(t *testing.T) {
	t.Parallel()

	for _, phase := range []int{-1, 1, 1 << 20} {
		for _, rt := range sessionRoutes() {
			if rt.name == "renew" {
				continue
			}

			t.Run(fmt.Sprintf("%s with phase %d", rt.name, phase), func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, wiringBackends()[0])
				l := s.launch()

				url := s.replica(func(cfg *runnerapi.Config) {
					cfg.Handoffs = phaseLookup{SessionStore: cfg.Handoffs, phase: phase}
				})

				status, body := l.do(via(rt.build(l), url))
				if status < http.StatusBadRequest || status >= http.StatusInternalServerError {
					t.Fatalf("%s with phase %d = %d %s, want a client error", rt.name, phase, status, body)
				}

				s.checkUntouched(t)
			})
		}
	}
}

// TestApplyPhaseCallsDeniedWithoutAcceptedClaim proves the session-layer check
// of the apply phase on the step, log and finish routes. The job layer is off
// (the recorder of the test has no gate), so only the session layer denies. A
// job whose accepted claim ended gets 409 claim-required, and a job whose claim
// the server refused gets 409 claim-overlap. Nothing reaches the recorder.
func TestApplyPhaseCallsDeniedWithoutAcceptedClaim(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, code string
		setup      func(t *testing.T, w *claimWorld) string
	}{
		{"an ended claim", protocol.ErrorClaimRequired, func(t *testing.T, w *claimWorld) string {
			t.Helper()
			w.registerClaim(t, "job-1", "aws_instance.a")

			return "job-1"
		}},
		{"a refused claim", protocol.ErrorClaimOverlap, func(t *testing.T, w *claimWorld) string {
			t.Helper()
			w.registerClaim(t, "job-1", "aws_instance.a")
			w.registerClaim(t, "job-2", "aws_instance.z")

			return "job-2"
		}},
	} {
		for _, rt := range sessionRoutes() {
			if rt.name == "renew" {
				continue
			}

			t.Run(tc.name+"/"+rt.name, func(t *testing.T) {
				t.Parallel()

				w := newClaimWorld(t, allowAllAuthorizer{})
				jobID := tc.setup(t, w)
				s := newApplyEnv(t, w, jobID)
				l := s.launch()

				// The session opened with the accepted claim. It ends, as the claim of
				// a runner that the server no longer serves does.
				now := time.UnixMilli(w.clock.Load()).UTC()
				_, err := w.registry.ReleaseByJob(t.Context(), w.env.fence, jobID, workspace.ClaimEndedByJob, now)
				if err != nil {
					t.Fatalf("release: %v", err)
				}

				if tc.code == protocol.ErrorClaimOverlap {
					w.refuseOverlap(t, "aws_instance.a")
				}

				l.expect(t, rt.name, rt.build(l), http.StatusConflict, tc.code)
				s.checkUntouched(t)
			})
		}
	}
}

// CheckHandoffToken passes the check to the wrapped store.
func (w fixedLookup) CheckHandoffToken(ctx context.Context, sum string, kind runner.SessionKind, now time.Time) error {
	return forwardHandoffCheck(ctx, w.SessionStore, sum, kind, now)
}

// CheckHandoffToken passes the check to the wrapped store.
func (p phaseLookup) CheckHandoffToken(ctx context.Context, sum string, kind runner.SessionKind, now time.Time) error {
	return forwardHandoffCheck(ctx, p.SessionStore, sum, kind, now)
}
