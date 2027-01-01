package runnerapi_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sessionRoute is a route of a job session, with a valid request for it.
type sessionRoute struct {
	name string
	// build returns the valid request of the route.
	build func(l *launcher) lcall
	// status is the status of a valid request.
	status int
	// call is the call that the recorder sees for a valid request, or empty.
	call string
}

func sessionRoutes() []sessionRoute {
	return []sessionRoute{
		{
			name: "renew", status: http.StatusOK, call: "",
			build: func(l *launcher) lcall { return l.post(protocol.PathSessionRenew, nil) },
		},
		{
			name: "step begin", status: http.StatusNoContent, call: "begin:init",
			build: func(l *launcher) lcall {
				return l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil)
			},
		},
		{
			name: "step end", status: http.StatusNoContent, call: "end:init",
			build: func(l *launcher) lcall {
				now := time.Now().UTC()

				return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
					ExitCode: 0, StartedAt: now, FinishedAt: now, LogChunks: 0, LogSHA256: "",
					CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
					HelperDenials: nil, GitRefusals: nil,
				})
			},
		},
		{
			name: "log", status: http.StatusNoContent, call: "log:init:0",
			build: func(l *launcher) lcall { return l.upload(logPath(0), []byte("hello\n")) },
		},
		{
			name: "finish", status: http.StatusNoContent, call: "",
			build: func(l *launcher) lcall {
				l.e.jobs.endPlan()

				return l.post(
					protocol.PathSessionFinish,
					protocol.Finish{
						Succeeded:     true,
						Message:       "",
						ResourcesLeft: nil,
						LeaseLost:     false,
						UnstoredState: nil,
					},
				)
			},
		},
	}
}

// sessionScenario changes the state or the request of a valid call, and says
// what the server answers.
type sessionScenario struct {
	name string
	// setup changes the state, or the request c, before the call.
	setup  func(s *sessionEnv, l *launcher, c *lcall)
	status int
	code   string
	// requestOnly marks a scenario that the server decides from the request
	// alone, before any read of the store: the dialect of the store does not
	// change the answer, so the scenario runs on the first backend only.
	requestOnly bool
}

func sessionScenarios() []sessionScenario {
	other := func(t *testing.T) ed25519.PrivateKey {
		t.Helper()

		_, priv := newKeyPair(t)

		return priv
	}

	return []sessionScenario{
		{name: "valid session", setup: nil, status: 0, code: "", requestOnly: false},
		{
			name: "wrong token: a proof of another key",
			setup: func(s *sessionEnv, _ *launcher, c *lcall) {
				c.key = other(s.t)
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
			requestOnly: true,
		},
		{
			name: "wrong token: an unknown session",
			setup: func(_ *sessionEnv, _ *launcher, c *lcall) {
				c.subject = runner.SessionIDPrefix + "unknown"
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof, requestOnly: false,
		},
		{
			name: "wrong token: the runner key",
			setup: func(s *sessionEnv, _ *launcher, c *lcall) {
				c.subject, c.key = s.runner.id, s.runner.priv
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
			requestOnly: true,
		},
		{
			name: "wrong token: a proof of another body",
			setup: func(_ *sessionEnv, _ *launcher, c *lcall) {
				c.signedBody = []byte("another body")
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
			requestOnly: true,
		},
		{
			name: "wrong token: a proof from two minutes ago",
			setup: func(s *sessionEnv, _ *launcher, c *lcall) {
				c.at = s.clock.now().Add(-2 * time.Minute)
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
			requestOnly: true,
		},
		{
			name:   "no release header",
			setup:  func(_ *sessionEnv, _ *launcher, c *lcall) { c.release = "-" },
			status: http.StatusBadRequest, code: protocol.ErrorInvalid,
			requestOnly: true,
		},
		{
			name:   "release outside the skew",
			setup:  func(_ *sessionEnv, _ *launcher, c *lcall) { c.release = "9.9.9" },
			status: http.StatusUpgradeRequired, code: "",
			requestOnly: true,
		},
		{
			name: "lost claim: another runner took the phase",
			setup: func(s *sessionEnv, _ *launcher, _ *lcall) {
				s.takeOver()
			},
			status: http.StatusConflict, code: protocol.ErrorClaimLost, requestOnly: false,
		},
		{
			name: "expired session: the lease passed",
			setup: func(s *sessionEnv, _ *launcher, _ *lcall) {
				s.lapse(s.work.Operation)
			},
			status: http.StatusConflict, code: protocol.ErrorClaimLost, requestOnly: false,
		},
		{
			name: "lost claim: the operation ended",
			setup: func(s *sessionEnv, _ *launcher, _ *lcall) {
				op := s.opState()
				if err := s.store.operations.Complete(s.t.Context(), op.Claim); err != nil {
					s.t.Fatalf("complete: %v", err)
				}
			},
			status: http.StatusConflict, code: protocol.ErrorClaimLost, requestOnly: false,
		},
	}
}

// routeRun is one route of a job session with one scenario on one backend.
type routeRun struct {
	b  backend
	rt sessionRoute
	sc sessionScenario
}

// routeRuns returns every route with every scenario on every backend.
func routeRuns() []routeRun {
	bs := backends()
	out := make([]routeRun, 0, len(bs)*len(sessionRoutes())*len(sessionScenarios()))

	for _, b := range bs {
		for _, rt := range sessionRoutes() {
			for _, sc := range sessionScenarios() {
				if sc.requestOnly && b.name != bs[0].name {
					continue
				}

				out = append(out, routeRun{b: b, rt: rt, sc: sc})
			}
		}
	}

	return out
}

// TestSessionRoutes sends every route of a job session each scenario: a valid
// session, and each way that a request fails. A refused request reaches
// neither the recorder nor the claimer.
func TestSessionRoutes(t *testing.T) {
	t.Parallel()

	for _, run := range routeRuns() {
		t.Run(run.b.name+"/"+run.rt.name+"/"+run.sc.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, run.b)
			l := s.launch()
			c := run.rt.build(l)

			if run.sc.setup != nil {
				run.sc.setup(s, l, &c)
			}

			status, body := l.do(c)

			if run.sc.status == 0 {
				run.checkValid(t, s, status, body)

				return
			}

			run.checkRefused(t, s, status, body)
		})
	}
}

// checkValid checks the answer to a valid request and the call that the
// recorder saw.
func (run routeRun) checkValid(t *testing.T, s *sessionEnv, status int, body []byte) {
	t.Helper()

	if status != run.rt.status {
		t.Fatalf("status = %d %s, want %d", status, body, run.rt.status)
	}

	wantCalls := []string(nil)
	if run.rt.call != "" {
		wantCalls = []string{run.rt.call}
	}

	if got := s.jobs.called(); !slices.Equal(got, wantCalls) {
		t.Fatalf("recorder calls = %v, want %v", got, wantCalls)
	}
}

// checkRefused checks the refusal of a request, and that it reached neither
// the recorder nor the claimer.
func (run routeRun) checkRefused(t *testing.T, s *sessionEnv, status int, body []byte) {
	t.Helper()

	if status != run.sc.status || (run.sc.code != "" && errorCode(t, body) != run.sc.code) {
		t.Fatalf("status = %d %s, want %d %s", status, body, run.sc.status, run.sc.code)
	}

	if got := s.jobs.called(); len(got) != 0 {
		t.Fatalf("a refused request reached the recorder: %v", got)
	}

	if n := s.claimer.finished.Load(); n != 0 {
		t.Fatalf("a refused request finished the phase %d times", n)
	}
}

// exchangeCase is one session exchange, with the part that it changes.
type exchangeCase struct {
	name   string
	change func(s *sessionEnv, x *exchange)
	status int
	code   string
}

// exchangeCases returns the exchanges of TestOpenSession: a valid one, and one
// for each wrong token, key, proof or state.
func exchangeCases() []exchangeCase {
	return []exchangeCase{
		{name: "valid exchange", change: nil, status: http.StatusOK, code: ""},
		{
			name:   "challenge signed by another key",
			change: func(s *sessionEnv, x *exchange) { _, x.priv = newKeyPair(s.t) },
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		{
			name:   "proof signed by another key",
			change: func(s *sessionEnv, x *exchange) { _, x.signer = newKeyPair(s.t) },
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		{
			name:   "proof of another subject",
			change: func(_ *sessionEnv, x *exchange) { x.subject = sha256Hex("another token") },
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		{
			name:   "challenge for another handoff token",
			change: func(_ *sessionEnv, x *exchange) { x.challenge = "dph_other" },
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		{
			name:   "proof from two minutes ago",
			change: func(s *sessionEnv, x *exchange) { x.at = s.clock.now().Add(-2 * time.Minute) },
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		{
			name:   "release outside the skew",
			change: func(_ *sessionEnv, x *exchange) { x.release = "9.9.9" },
			status: http.StatusUpgradeRequired, code: "",
		},
		{
			name:   "key that is not an Ed25519 key",
			change: func(_ *sessionEnv, x *exchange) { x.pub = []byte("short") },
			status: http.StatusBadRequest, code: protocol.ErrorInvalid,
		},
		{
			name:   "token that is not a handoff token",
			change: func(_ *sessionEnv, x *exchange) { x.token = "dpj_" + strings.Repeat("a", 64) },
			status: http.StatusBadRequest, code: protocol.ErrorInvalid,
		},
		{
			name:   "unknown handoff token",
			change: func(_ *sessionEnv, x *exchange) { x.token = runner.HandoffTokenPrefix + strings.Repeat("a", 64) },
			status: http.StatusNotFound, code: protocol.ErrorNotFound,
		},
		{
			name: "expired handoff token",
			change: func(s *sessionEnv, x *exchange) {
				s.clock.advance(runner.HandoffTokenTTL + time.Second)
				x.at = s.clock.now()
			},
			status: http.StatusUnauthorized, code: protocol.ErrorTokenExpired,
		},
		{
			name:   "lost claim: the lease passed",
			change: func(s *sessionEnv, _ *exchange) { s.lapse(s.work.Operation) },
			status: http.StatusConflict, code: protocol.ErrorClaimLost,
		},
	}
}

// TestOpenSession proves the session exchange: a valid exchange answers the
// assignment, and each wrong token, key, proof or state fails with its code.
func TestOpenSession(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		for _, tc := range exchangeCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				tc.run(t, newSessionEnv(t, b))
			})
		}
	}
}

// TestOpenSessionNamesTheProfile proves that the assignment of a job with pins
// names a profile, so that a launcher that cannot deliver it refuses each tool
// step.
func TestOpenSessionNamesTheProfile(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			pin, err := job.NewProfilePin(job.ProfilePinParams{
				Attachment: "pat-1", Authority: "prn-base", Object: identity.NamespaceObject("acme"),
				Root: job.ProfileRevision{ID: "prf-1", Name: "shared/base", Revision: 1}, Reads: nil,
			})
			if err != nil {
				t.Fatal(err)
			}

			s := newSessionEnv(t, b)
			s.jobs.pins = []job.ProfilePin{pin}

			status, body := s.sendExchange(s.newExchange(s.runner.handoff(s.work.Operation)))
			if status != http.StatusOK {
				t.Fatalf("exchange = %d %s, want 200", status, body)
			}

			var resp protocol.SessionResponse

			decode(t, body, &resp)

			if got := resp.Assignment.Profiles; resp.Assignment.Profile != "" || len(got) != 1 ||
				got[0].Name != "shared/base" {
				t.Errorf("profile = %q, profiles = %+v, want the first pin only", resp.Assignment.Profile, got)
			}
		})
	}
}

// run sends the exchange of the case and checks the answer.
func (tc exchangeCase) run(t *testing.T, s *sessionEnv) {
	t.Helper()

	x := s.newExchange(s.runner.handoff(s.work.Operation))

	if tc.change != nil {
		tc.change(s, &x)
	}

	status, body := s.sendExchange(x)
	if status != tc.status || (tc.code != "" && errorCode(t, body) != tc.code) {
		t.Fatalf("exchange = %d %s, want %d %s", status, body, tc.status, tc.code)
	}

	if tc.status == http.StatusOK {
		checkSessionResponse(t, s, body)
	}
}

// checkSessionResponse checks the answer to a valid exchange.
func checkSessionResponse(t *testing.T, s *sessionEnv, body []byte) {
	t.Helper()

	var resp protocol.SessionResponse

	decode(t, body, &resp)

	if !strings.HasPrefix(resp.Session, runner.SessionIDPrefix) || resp.AssignmentVersion != runner.AssignmentVersion {
		t.Fatalf("session = %q version %d, want a session ID and version %d", resp.Session, resp.AssignmentVersion,
			runner.AssignmentVersion)
	}

	if resp.Lease.Std() != runner.DefaultLease || !resp.ExpiresAt.Equal(s.opState().Claim.ExpiresAt.UTC()) {
		t.Fatalf("lease = %v expires %v, want the lease and the expiry of the claim", resp.Lease.Std(), resp.ExpiresAt)
	}

	checkAssignment(t, &resp.Assignment)

	// The runner now sees the session and stops renewing.
	if renewed := s.runner.renew(s.work.Operation); !renewed.SessionOpen {
		t.Fatalf("renew by the runner after the exchange = %+v, want sessionOpen", renewed)
	}
}

// checkAssignment checks the assignment of the plan phase of the test job.
func checkAssignment(t *testing.T, a *protocol.Assignment) {
	t.Helper()

	if a.Namespace != "acme" || a.Tool != "opentofu" || a.Job != phaseKey || a.Phase != string(job.PhasePlan) ||
		a.ServerURL != serverURL || a.GitCredentials != string(runner.GitCredentialsNone) ||
		a.Profile != "" {
		t.Fatalf("assignment = %+v, want the plan phase of the unit with git credentials none and no profile", a)
	}

	if a.TimeLimit.Std() != planTimeLimit {
		t.Errorf("time limit = %v, want %v", a.TimeLimit.Std(), planTimeLimit)
	}

	if a.Source != nil || a.Plan != nil {
		t.Fatalf("assignment has a source or a plan: %+v", a)
	}

	checkPlanSteps(t, a)
}

// checkPlanSteps checks that the assignment holds the steps of the plan phase only.
func checkPlanSteps(t *testing.T, a *protocol.Assignment) {
	t.Helper()

	names := make([]string, 0, len(a.Steps))
	for i := range a.Steps {
		names = append(names, a.Steps[i].Name)
	}

	if !slices.Equal(names, []string{"init", "plan"}) {
		t.Fatalf("steps = %v, want the steps of the plan phase only", names)
	}
}

// TestOpenSessionUsesTheTokenOnce proves that a second exchange of one
// handoff token fails with token-used, and that a replay of one proof opens
// nothing. The token check comes before the nonce, so the replay of a proof of
// a used token answers token-used.
func TestOpenSessionUsesTheTokenOnce(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			token := s.runner.handoff(s.work.Operation)
			first := s.newExchange(token)

			if status, body := s.sendExchange(first); status != http.StatusOK {
				t.Fatalf("first exchange = %d %s, want 200", status, body)
			}

			status, body := s.sendExchange(first)
			if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorTokenUsed {
				t.Fatalf("replayed exchange = %d %s, want 401 token-used", status, body)
			}

			second := s.newExchange(token)

			status, body = s.sendExchange(second)
			if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorTokenUsed {
				t.Fatalf("second exchange = %d %s, want 401 token-used", status, body)
			}
		})
	}
}

// TestSessionRenewExtendsTheLease proves that a renewal moves the expiry of
// the claim, and that a renewal during a cancel says so and still extends it.
func TestSessionRenewExtendsTheLease(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()

			// Shorten the lease so that a renewal has a later expiry to show.
			short, err := s.store.operations.Extend(t.Context(), s.opState().Claim, time.Minute)
			if err != nil {
				t.Fatalf("extend: %v", err)
			}

			resp := renewOf(t, l)

			// The launcher measures the end of its claim with the lease of the
			// answer: the lease of the pool.
			if resp.Lease.Std() != runner.DefaultLease ||
				!resp.ExpiresAt.After(short.ExpiresAt) || !resp.ExpiresAt.Equal(s.opState().Claim.ExpiresAt.UTC()) ||
				resp.Canceled || resp.SessionOpen {
				t.Fatalf(
					"renew = %+v after %v, want the lease of the pool and the extended expiry of the store",
					resp,
					short.ExpiresAt,
				)
			}

			if err = s.store.operations.Cancel(t.Context(), durable.ID(s.work.Operation)); err != nil {
				t.Fatalf("cancel: %v", err)
			}

			resp = renewOf(t, l)
			if !resp.Canceled || !resp.ExpiresAt.Equal(s.opState().Claim.ExpiresAt.UTC()) {
				t.Fatalf("renew during a cancel = %+v, want canceled with the extended expiry", resp)
			}
		})
	}
}

// TestSessionRenewIsRefusedAfterTheCancelBound proves that a renewal that
// comes after runner.SessionCancelBound from a cancel answers 409 claim-lost
// and does not move the expiry, and that a renewal inside the bound still
// works.
func TestSessionRenewIsRefusedAfterTheCancelBound(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()
			op := durable.ID(s.work.Operation)

			if err := s.store.operations.Cancel(t.Context(), op); err != nil {
				t.Fatalf("cancel: %v", err)
			}

			s.ageCancel(t, op, runner.SessionCancelBound-time.Minute)

			if resp := renewOf(t, l); !resp.Canceled {
				t.Fatalf("renew inside the bound = %+v, want canceled", resp)
			}

			s.ageCancel(t, op, runner.SessionCancelBound+time.Minute)

			before := s.opState().Claim.ExpiresAt

			status, body := l.do(l.post(protocol.PathSessionRenew, nil))
			if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorClaimLost {
				t.Fatalf("renew after the bound = %d %s, want 409 claim-lost", status, body)
			}

			if after := s.opState().Claim.ExpiresAt; !after.Equal(before) {
				t.Fatalf("expiry after a refused renewal = %v, want %v", after, before)
			}
		})
	}
}

// ageCancel sets the time of the cancel of the operation op to age before the
// clock of the database.
func (s *sessionEnv) ageCancel(t *testing.T, op durable.ID, age time.Duration) {
	t.Helper()

	if err := s.store.ageCancel(t.Context(), string(op), age); err != nil {
		t.Fatalf("age the cancel: %v", err)
	}
}

// renewOf renews the claim of the launcher and returns the answer.
func renewOf(t *testing.T, l *launcher) protocol.RenewResponse {
	t.Helper()

	status, body := l.do(l.post(protocol.PathSessionRenew, nil))
	if status != http.StatusOK {
		t.Fatalf("renew = %d %s, want 200", status, body)
	}

	var resp protocol.RenewResponse

	decode(t, body, &resp)

	return resp
}

// TestFinishTwice proves that a finish ends the phase once, and that a second
// finish fails with claim-lost and changes nothing.
func TestFinishTwice(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()
			finish := protocol.Finish{
				Succeeded:     false,
				Message:       "the plan failed",
				ResourcesLeft: nil,
				LeaseLost:     false,
				UnstoredState: nil,
			}

			l.expect(t, "finish", l.post(protocol.PathSessionFinish, finish), http.StatusNoContent, "")
			l.expect(t, "second finish", l.post(protocol.PathSessionFinish, finish), http.StatusConflict,
				protocol.ErrorClaimLost)

			if n := s.claimer.finished.Load(); n != 1 {
				t.Fatalf("phase finished %d times, want 1", n)
			}

			if o := s.claimer.outcome.Load(); o == nil || o.Succeeded || o.Message != finish.Message {
				t.Fatalf("outcome = %+v, want the failed outcome of the launcher", o)
			}

			// A step write after the end is refused: the claim is gone.
			begin := l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil)
			l.expect(t, "step begin after the finish", begin, http.StatusConflict, protocol.ErrorClaimLost)
		})
	}
}

// expect sends the call and fails unless the answer has the status and,
// when code is not empty, the code.
func (l *launcher) expect(t *testing.T, what string, c lcall, wantStatus int, code string) {
	t.Helper()

	status, body := l.do(c)
	if status != wantStatus || (code != "" && errorCode(t, body) != code) {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, code)
	}
}

// TestStepWriteWithALostClaim proves the fence of a step write: after another
// runner took the phase, no write of the old session reaches the recorder,
// also a write that carries a valid proof of the old session key.
func TestStepWriteWithALostClaim(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()

			l.expect(t, "step begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			s.takeOver()

			writes := []lcall{
				l.post(stepPath(protocol.PathSessionStepBegin, "plan"), nil),
				l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
					ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
					CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
					HelperDenials: nil, GitRefusals: nil,
				}),
				l.upload(logPath(0), []byte("late output")),
				l.post(
					protocol.PathSessionFinish,
					protocol.Finish{
						Succeeded:     true,
						Message:       "",
						ResourcesLeft: nil,
						LeaseLost:     false,
						UnstoredState: nil,
					},
				),
			}

			for _, c := range writes {
				l.expect(t, c.method+" "+c.path+" after the takeover", c, http.StatusConflict,
					protocol.ErrorClaimLost)
			}

			if got := s.jobs.called(); !slices.Equal(got, []string{"begin:init"}) {
				t.Fatalf("recorder calls = %v, want only the write before the takeover", got)
			}
		})
	}
}

// endRefusals returns the audit entries of the exit reports that the server
// refused.
func (a *testAudit) endRefusals() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Action == "runner.step.end-refused" {
			out = append(out, a.entries[i])
		}
	}

	return out
}

// endedCode returns the exit code that the recorder stored for the step init.
func (f *sessionJobs) endedCode() (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	code, ok := f.ended["init"]

	return code, ok
}

// TestStepEndRefusalsAreAudited proves that each refused exit report writes one
// denial entry with the action runner.step.end-refused: a second report with
// another exit code answers 409 conflict and keeps the stored code, and a
// report of a claim that the recorder finds lost answers 409 claim-lost. With
// the call of recordEndRefusal removed, each case finds no entry.
func TestStepEndRefusalsAreAudited(t *testing.T) {
	t.Parallel()

	end := func(l *launcher, code int) lcall {
		return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
			ExitCode: code, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
			CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
			HelperDenials: nil, GitRefusals: nil,
		})
	}

	for _, b := range wiringBackends() {
		t.Run(b.name+"/second exit report with another code", func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "first end", end(l, 0), http.StatusNoContent, "")
			l.expect(t, "second end", end(l, 1), http.StatusConflict, protocol.ErrorConflict)

			if code, ok := s.jobs.endedCode(); !ok || code != 0 {
				t.Fatalf("stored exit code = %d, %v, want 0", code, ok)
			}

			checkEndRefusal(t, s, log, "conflict")
		})

		t.Run(b.name+"/lost claim", func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.jobs.failWith("end", fmt.Errorf("record: %w", durable.ErrClaimLost))
			l.expect(t, "end under a lost claim", end(l, 0), http.StatusConflict, protocol.ErrorClaimLost)

			checkEndRefusal(t, s, log, "claim-lost")
		})

		t.Run(b.name+"/token from another claim", func(t *testing.T) {
			t.Parallel()

			// The store of the sessions still finds the claim live, as in the
			// time between the session check and the read of the operation.
			// The operation names the next token, so the claim of the session
			// is not the running claim.
			next := &atomic.Bool{}
			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Operations = nextClaimOperations{Store: cfg.Operations, next: next}
			})
			l := s.launch()

			next.Store(true)

			l.expect(t, "end with the token of another claim", end(l, 0), http.StatusConflict,
				protocol.ErrorClaimLost)

			if got := s.jobs.called(); len(got) != 0 {
				t.Fatalf("recorder calls = %v, want none", got)
			}

			checkEndRefusal(t, s, log, "claim-lost")
		})

		runInvalidEndRefusals(t, b, end)

		// The session layer refuses this report before the proof check. The
		// entry is unverified, in the installation scope.
		t.Run(b.name+"/lost claim before the proof", func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.takeOver()
			l.expect(t, "end after the takeover", end(l, 0), http.StatusConflict, protocol.ErrorClaimLost)

			entries := log.endRefusals()
			if len(entries) != 1 {
				t.Fatalf("end refusal entries = %+v, want 1", entries)
			}

			checkUnverifiedEndRefusal(t, s, l, &entries[0])
		})

		// Fail closed: a failure of the server also refuses the report, so it
		// gets an entry with the reason unavailable.
		t.Run(b.name+"/failure of the server", func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.jobs.failWith("end", fmt.Errorf("record: %w", namespace.ErrFenced))
			l.expect(t, "end with a stale fence", end(l, 0), http.StatusServiceUnavailable,
				protocol.ErrorUnavailable)

			checkEndRefusal(t, s, log, "unavailable")
		})

		runRecorderErrorReasons(t, b, end)
	}
}

// runRecorderErrorReasons runs the cases of TestStepEndRefusalsAreAudited that
// inject one error of the recorder for each mapping of endRefusalReason and
// check the reason of the audit entry. With a mapping removed from
// endRefusalReason, its cases find the reason unavailable.
func runRecorderErrorReasons(t *testing.T, b backend, end func(l *launcher, code int) lcall) {
	t.Helper()

	reasons := []struct {
		name   string
		err    error
		reason string
	}{
		{"job canceled", job.ErrCanceled, "canceled"},
		{"durable canceled", durable.ErrCanceled, "canceled"},
		{"job invalid", job.ErrInvalid, "invalid"},
		{"runner invalid", runner.ErrInvalid, "invalid"},
		{"log differs", job.ErrLogDiffers, "conflict"},
		{"step done", durable.ErrStepDone, "conflict"},
		{"job claim lost", job.ErrClaimLost, "claim-lost"},
		{"runner claim lost", runner.ErrClaimLost, "claim-lost"},
	}

	for _, tc := range reasons {
		t.Run(b.name+"/recorder error "+tc.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.jobs.failWith("end", fmt.Errorf("record: %w", tc.err))

			if status, body := l.do(end(l, 0)); status < 400 {
				t.Fatalf("answer = %d %s, want a refusal", status, body)
			}

			checkEndRefusal(t, s, log, tc.reason)
		})
	}
}

// runInvalidEndRefusals runs the cases of TestStepEndRefusalsAreAudited that
// the handler refuses after the proof check and before it reads the phase or
// the step. Each case answers 400 invalid and writes one entry. With the call
// of recordUnphasedEndRefusal or recordEndRefusal removed, the case finds no
// entry.
func runInvalidEndRefusals(t *testing.T, b backend, end func(l *launcher, code int) lcall) {
	t.Helper()

	invalid := []struct {
		name string
		call func(l *launcher) lcall
		step string
	}{
		{
			name: "body with no field that the server knows",
			call: func(l *launcher) lcall {
				return l.post(stepPath(protocol.PathSessionStepEnd, "init"), map[string]any{"unknown": 1})
			},
			step: "init",
		},
		{
			name: "exit code out of range",
			call: func(l *launcher) lcall { return end(l, job.MaxExitCode+1) },
			step: "init",
		},
		{
			name: "step name not valid",
			call: func(l *launcher) lcall {
				return l.post(stepPath(protocol.PathSessionStepEnd, "Not_Valid"), protocol.StepEnd{
					ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
					CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
					HelperDenials: nil, GitRefusals: nil,
				})
			},
			step: "(invalid)",
		},
		// The body is refused before the phase is read, so the label comes from
		// the fallback of recordUnphasedEndRefusal. With the fallback removed, the
		// entry holds the unchecked name.
		{
			name: "body and step name not valid",
			call: func(l *launcher) lcall {
				return l.post(stepPath(protocol.PathSessionStepEnd, "Not_Valid"), map[string]any{"unknown": 1})
			},
			step: "(invalid)",
		},
	}

	for _, tc := range invalid {
		t.Run(b.name+"/"+tc.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			l.expect(t, tc.name, tc.call(l), http.StatusBadRequest, protocol.ErrorInvalid)

			if got := s.jobs.called(); len(got) != 0 {
				t.Fatalf("recorder calls = %v, want none", got)
			}

			checkEndRefusalOf(t, s, log, "invalid", tc.step)

			if e := log.endRefusals()[0]; strings.Contains(e.Reason, "Not_Valid") {
				t.Fatalf("entry = %+v, want no unchecked step name", e)
			}
		})
	}
}

// nextClaimOperations is a durable.Store whose Get returns each operation with
// the next claim token once next is set, as after another runner took the
// phase.
type nextClaimOperations struct {
	durable.Store

	next *atomic.Bool
}

func (o nextClaimOperations) Get(ctx context.Context, id durable.ID) (durable.Operation, error) {
	op, err := o.Store.Get(ctx, id)
	if err != nil {
		return op, fmt.Errorf("get: %w", err)
	}

	if o.next.Load() {
		op.Claim.Token++
	}

	return op, nil
}

// checkEndRefusal checks that the audit log holds one denial of the runner of s
// for an exit report, with the reason, the claim and the job, and no exit code.
func checkEndRefusal(t *testing.T, s *sessionEnv, log *testAudit, reason string) {
	t.Helper()

	checkEndRefusalOf(t, s, log, reason, "init")
}

// checkEndRefusalOf is checkEndRefusal for the step label step.
func checkEndRefusalOf(t *testing.T, s *sessionEnv, log *testAudit, reason, step string) {
	t.Helper()

	entries := log.endRefusals()
	if len(entries) != 1 {
		t.Fatalf("end refusal entries = %+v, want 1", entries)
	}

	e := entries[0]
	// The job is the job of the claim, never the placeholder of a job that the
	// server could not read. The namespace is the namespace of the runner.
	checkEndRefusalJob(t, s, &e)

	if e.Outcome != audit.OutcomeDenied || e.Subject != s.runner.id ||
		!strings.Contains(e.Reason, "job "+s.work.Job+";") ||
		!strings.Contains(e.Reason, "reason "+reason+";") ||
		!strings.Contains(e.Reason, "claim "+s.work.Operation+" ") ||
		!strings.Contains(e.Reason, "step "+step) {
		t.Fatalf("entry = %+v, want a denial of the runner with the reason %s, the claim, the job and the step",
			e, reason)
	}
}

// checkEndRefusalJob checks that the entry names the real job of the claim and
// the namespace of the runner, and not the placeholder of an unread job.
func checkEndRefusalJob(t *testing.T, s *sessionEnv, e *audit.Entry) {
	t.Helper()

	if s.work.Job == "" || e.JobID != s.work.Job || e.JobID == "(unknown)" || e.Namespace != "acme" ||
		strings.Contains(e.Reason, "(unknown)") {
		t.Fatalf("entry = %+v, want the job %q and the namespace acme", *e, s.work.Job)
	}
}

// helperDenialEnd returns the call of the step end of the step init with the
// helper denials of the launcher.
func helperDenialEnd(l *launcher, denials []protocol.HelperDenial) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
		HelperDenials: denials, GitRefusals: nil,
	})
}

// helperDenialEntries returns the audit entries of the helper denials.
func (a *testAudit) helperDenialEntries() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Action == "runner.helper.denied" {
			out = append(out, a.entries[i])
		}
	}

	return out
}

// failingHelperAudit fails the append of the entry of a helper denial, while
// fail is set. Every other entry goes to the test audit.
type failingHelperAudit struct {
	*testAudit

	fail atomic.Bool
}

func (a *failingHelperAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if e.Action == "runner.helper.denied" && a.fail.Load() {
		return audit.Entry{}, context.DeadlineExceeded
	}

	return a.testAudit.Append(ctx, fence, e)
}

// TestStepEndHelperDenialsAreChecked proves the record of the helper denials in
// a step end. A hostile list is refused with 400 and one entry of the refused
// step end, and no denial entry is written. A valid list writes one entry with
// the outcome denied that names each reason and its count. A failed append
// answers 503, and the retry of the end writes the entry.
//
// Removal test: remove the reason check, and the row "other" stores.
func TestStepEndHelperDenialsAreChecked(t *testing.T) {
	t.Parallel()

	tooMany := make([]protocol.HelperDenial, 0, len(protocol.HelperDeniedReasons())+1)
	for _, r := range protocol.HelperDeniedReasons() {
		tooMany = append(tooMany, protocol.HelperDenial{Reason: r, Count: 1})
	}

	tooMany = append(tooMany, protocol.HelperDenial{Reason: protocol.HelperDeniedPeer, Count: 1})

	hostile := []struct {
		name    string
		denials []protocol.HelperDenial
	}{
		{"unknown reason", []protocol.HelperDenial{{Reason: "other", Count: 1}}},
		{"empty reason", []protocol.HelperDenial{{Reason: "", Count: 1}}},
		{"one reason twice", []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedPeer, Count: 1},
			{Reason: protocol.HelperDeniedPeer, Count: 2},
		}},
		{"more entries than reasons", tooMany},
		{"count of zero", []protocol.HelperDenial{{Reason: protocol.HelperDeniedPeer, Count: 0}}},
		{"negative count", []protocol.HelperDenial{{Reason: protocol.HelperDeniedPeer, Count: -1}}},
		{"count above the maximum", []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedPeer, Count: protocol.MaxHelperDenialCount + 1},
		}},
		{"reason with CR", []protocol.HelperDenial{{Reason: "peer\r", Count: 1}}},
		{"reason with LF", []protocol.HelperDenial{{Reason: "peer\n", Count: 1}}},
	}

	for _, b := range wiringBackends() {
		for _, tc := range hostile {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				checkHostileHelperDenials(t, b, tc.denials)
			})
		}

		t.Run(b.name+"/no helper denials", func(t *testing.T) {
			t.Parallel()

			checkNoHelperDenials(t, b)
		})

		t.Run(b.name+"/peer 2 and limit 1", func(t *testing.T) {
			t.Parallel()

			checkPeerAndLimitDenials(t, b)
		})

		t.Run(b.name+"/audit append fails", func(t *testing.T) {
			t.Parallel()

			checkHelperDenialsWhileAuditFails(t, b)
		})
	}
}

// checkHostileHelperDenials sends a hostile list of helper denials. The step
// end is refused, and no denial entry is written.
func checkHostileHelperDenials(t *testing.T, b backend, denials []protocol.HelperDenial) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end with helper denials", helperDenialEnd(l, denials),
		http.StatusBadRequest, protocol.ErrorInvalid)

	if code, ok := s.jobs.endedCode(); ok {
		t.Fatalf("stored exit code = %d, want the step end refused", code)
	}

	checkEndRefusal(t, s, log, "invalid")

	if got := log.helperDenialEntries(); len(got) != 0 {
		t.Fatalf("helper denial entries = %+v, want none", got)
	}
}

// checkNoHelperDenials sends a step end without denials. No denial entry is
// written.
func checkNoHelperDenials(t *testing.T, b backend) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end with no helper denials", helperDenialEnd(l, nil), http.StatusNoContent, "")

	if got := log.helperDenialEntries(); len(got) != 0 {
		t.Fatalf("helper denial entries = %+v, want none", got)
	}
}

// checkPeerAndLimitDenials sends peer 2 and limit 1. One denial entry names
// both reasons and has the outcome denied.
func checkPeerAndLimitDenials(t *testing.T, b backend) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)
	l := s.launch()

	denials := []protocol.HelperDenial{
		{Reason: protocol.HelperDeniedPeer, Count: 2},
		{Reason: protocol.HelperDeniedLimit, Count: 1},
	}

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end with helper denials", helperDenialEnd(l, denials), http.StatusNoContent, "")

	got := log.helperDenialEntries()
	if len(got) != 1 {
		t.Fatalf("helper denial entries = %+v, want 1", got)
	}

	if got[0].Outcome != audit.OutcomeDenied || !strings.Contains(got[0].Reason, "peer 2") ||
		!strings.Contains(got[0].Reason, "limit 1") {
		t.Fatalf("entry = %+v, want a denial that names peer 2 and limit 1", got[0])
	}
}

// checkHelperDenialsWhileAuditFails fails the audit append of the denial entry.
// The step end answers 503 and writes no entry. The retry writes the entry.
func checkHelperDenialsWhileAuditFails(t *testing.T, b backend) {
	t.Helper()

	failing := &failingHelperAudit{testAudit: nil, fail: atomic.Bool{}}
	failing.fail.Store(true)

	s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		base, ok := cfg.Audit.(*testAudit)
		if !ok {
			t.Error("the handler has no test audit log")
		}

		failing.testAudit = base
		cfg.Audit = failing
	})
	l := s.launch()

	denials := []protocol.HelperDenial{{Reason: protocol.HelperDeniedPeer, Count: 2}}

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end with the audit down", helperDenialEnd(l, denials),
		http.StatusServiceUnavailable, protocol.ErrorUnavailable)

	if got := log.helperDenialEntries(); len(got) != 0 {
		t.Fatalf("helper denial entries = %+v, want none while the store fails", got)
	}

	failing.fail.Store(false)

	l.expect(t, "retry", helperDenialEnd(l, denials), http.StatusNoContent, "")

	if got := log.helperDenialEntries(); len(got) != 1 {
		t.Fatalf("helper denial entries after the retry = %+v, want 1", got)
	}
}

// TestRecorderErrorsAnswerTheirCodes proves the code of each error that the
// recorder returns for the step and log paths.
func TestRecorderErrorsAnswerTheirCodes(t *testing.T) {
	t.Parallel()

	errors := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"canceled", job.ErrCanceled, http.StatusConflict, protocol.ErrorCanceled},
		{"step done", durable.ErrStepDone, http.StatusConflict, protocol.ErrorConflict},
		{"chunk conflict", job.ErrConflict, http.StatusConflict, protocol.ErrorConflict},
		{"invalid", job.ErrInvalid, http.StatusBadRequest, protocol.ErrorInvalid},
		{"claim lost", durable.ErrClaimLost, http.StatusConflict, protocol.ErrorClaimLost},
		{"job claim lost", job.ErrClaimLost, http.StatusConflict, protocol.ErrorClaimLost},
		{"stale fence", namespace.ErrFenced, http.StatusServiceUnavailable, protocol.ErrorUnavailable},
		{"unknown job", job.ErrNotFound, http.StatusNotFound, protocol.ErrorNotFound},
	}

	routes := []struct {
		name   string
		method string
		build  func(l *launcher) lcall
	}{
		{"begin", "begin", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil)
		}},
		{"end", "end", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
				ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			})
		}},
		{"log", "log", func(l *launcher) lcall { return l.upload(logPath(0), []byte("x")) }},
	}

	for _, b := range wiringBackends() {
		for _, rt := range routes {
			for _, tc := range errors {
				t.Run(b.name+"/"+rt.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()

					s := newSessionEnv(t, b)
					l := s.launch()

					s.jobs.failWith(rt.method, fmt.Errorf("record: %w", tc.err))

					status, body := l.do(rt.build(l))
					if status != tc.status || errorCode(t, body) != tc.code {
						t.Fatalf("answer = %d %s, want %d %s", status, body, tc.status, tc.code)
					}
				})
			}
		}
	}
}

// TestLogAndStepEnd proves a whole step: the begin, the chunks with a retry,
// and the end with the count and the hash of the log.
func TestLogAndStepEnd(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()
			chunks := [][]byte{[]byte("first\n"), []byte("second\n")}

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")

			for i, chunk := range chunks {
				l.expect(t, "chunk", l.upload(logPath(i), chunk), 204, "")
			}

			// A retry of a chunk changes nothing. A known number with another
			// body fails with conflict.
			l.expect(t, "retry of chunk 0", l.upload(logPath(0), chunks[0]), 204, "")
			l.expect(t, "chunk 0 with another body", l.upload(logPath(0), []byte("changed\n")),
				http.StatusConflict, protocol.ErrorConflict)

			checkStepEnd(t, l, chunks)

			// The three refused ends write nothing. Only the last end writes.
			want := []string{
				"begin:init", "log:init:0", "log:init:1", "log:init:0", "log:init:0", "refused:init", "refused:init",
				"refused:init", "end:init",
			}
			if got := s.jobs.called(); !slices.Equal(got[:len(want)], want) {
				t.Fatalf("recorder calls = %v, want %v first", got, want)
			}
		})
	}
}

// checkStepEnd ends the step init with a count or a hash of the log that is
// not the log that the server holds, and then with the right ones.
func checkStepEnd(t *testing.T, l *launcher, chunks [][]byte) {
	t.Helper()

	whole := sha256.Sum256(bytes.Join(chunks, nil))
	end := protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: len(chunks),
		LogSHA256:     hex.EncodeToString(whole[:]),
		CleanupMode:   protocol.CleanupProcessGroup,
		SweepFailure:  protocol.SweepFailureNone,
		RunAs:         nil,
		HelperDenials: nil, GitRefusals: nil,
	}

	badHash := end
	badHash.LogSHA256 = strings.Repeat("0", sha256.Size*2)

	badCount := end
	badCount.LogChunks = len(chunks) + 1

	path := stepPath(protocol.PathSessionStepEnd, "init")

	l.expect(t, "end with another log hash", l.post(path, badHash), http.StatusConflict, protocol.ErrorConflict)

	// The text names the cause: the log differs, not the job.
	if status, body := l.do(l.post(path, badHash)); status != http.StatusConflict ||
		!strings.Contains(string(body), "the log differs from the stored chunks") {
		t.Fatalf("end with another log hash = %d %s, want the text about the log", status, body)
	}
	l.expect(t, "end with another chunk count", l.post(path, badCount), http.StatusConflict,
		protocol.ErrorConflict)
	l.expect(t, "end", l.post(path, end), 204, "")
}

// logSeedOf is the log counter that a cap case seeds for one step.
type logSeedOf struct {
	step   string
	chunks int
	bytes  int64
}

// seedSteps returns n seeded steps of the phase. Each one counts the given
// number of chunks and size bytes.
func seedSteps(n, chunks int, size int64) []logSeedOf {
	out := make([]logSeedOf, 0, n)
	for i := range n {
		out = append(out, logSeedOf{step: "seeded-" + strconv.Itoa(i), chunks: chunks, bytes: size})
	}

	return out
}

// TestLogPhaseCapStoresNothing proves the caps of the log in the reserve of a
// chunk: a chunk that passes the byte cap of its step, or the chunk or byte
// cap of the phase, is refused with invalid and the server keeps no byte of
// it. The reserve runs the shared rule of the store adapters with the caps
// that the handler gives. In a phase case, each seeded step is below the caps
// of a step and the step of the chunk has no log, so only the phase check can
// refuse the chunk. The audit entry names the reason of the cap: cap-step or
// cap-phase.
func TestLogPhaseCapStoresNothing(t *testing.T) {
	t.Parallel()

	// The fewest steps below the step caps whose sum reaches the phase cap.
	chunkSteps := protocol.MaxLogChunksPerPhase/(protocol.MaxLogChunksPerStep-1) + 1
	byteSteps := protocol.MaxLogBytesPerPhase/(protocol.MaxLogBytesPerStep-1) + 1

	cases := []struct {
		name string
		seed []logSeedOf
		seq  int
		cap  job.LogCap
	}{
		{"step byte cap", []logSeedOf{{"init", 1, protocol.MaxLogBytesPerStep}}, 1, job.LogCapStepBytes},
		{
			"phase chunk cap", seedSteps(chunkSteps, protocol.MaxLogChunksPerStep-1, 0), 0,
			job.LogCapPhaseChunks,
		},
		{"phase byte cap", seedSteps(byteSteps, 1, protocol.MaxLogBytesPerStep-1), 0, job.LogCapPhaseBytes},
	}

	for _, b := range backends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				checkCapStoresNothing(t, b, tc.seed, tc.seq, tc.cap)
			})
		}
	}
}

// checkCapStoresNothing seeds the log counters, sends chunk seq of the step
// init, and checks that the cap want refuses it with invalid, that no byte is
// stored, and that one audit entry names the reason of the cap.
func checkCapStoresNothing(t *testing.T, b backend, seeds []logSeedOf, seq int, want job.LogCap) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)
	for _, seed := range seeds {
		s.jobs.seedLog(seed.step, seed.chunks, seed.bytes)
	}

	l := s.launch()

	status, body := l.do(l.upload(logPath(seq), []byte("x")))

	var e protocol.Error

	decode(t, body, &e)

	if status != http.StatusBadRequest || e.Code != protocol.ErrorInvalid ||
		e.Message != "the log of the step or of the phase is at its cap" {
		t.Fatalf("a chunk above the cap %s = %d %s, want 400 %s with the cap message", want, status, body,
			protocol.ErrorInvalid)
	}

	if got := s.jobs.initChunks(); len(got) != 0 {
		t.Fatalf("a refused chunk stored %d chunks", len(got))
	}

	reason := "cap-phase"
	if want == job.LogCapStepBytes {
		reason = "cap-step"
	}

	entries := log.logRefusals()
	if len(entries) != 1 || !strings.Contains(entries[0].Reason, "reason "+reason+";") {
		t.Fatalf("refusal entries = %+v, want one with the reason %s", entries, reason)
	}
}

// TestLogStepChunkCapStoresNothing proves the cap of the chunks of one step:
// the chunk at the cap is refused and stores nothing.
func TestLogStepChunkCapStoresNothing(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()

			status, body := l.do(l.upload(logPath(protocol.MaxLogChunksPerStep), []byte("x")))
			if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
				t.Fatalf("a chunk at the step cap = %d %s, want 400 %s", status, body, protocol.ErrorInvalid)
			}

			if got := s.jobs.initChunks(); len(got) != 0 {
				t.Fatalf("a refused chunk stored %d chunks", len(got))
			}
		})
	}
}

// requestCheck is a request of a valid session that fails a check of the
// handler.
type requestCheck struct {
	name  string
	build func(l *launcher) lcall
	code  string
}

// requestChecks returns the requests that TestSessionRequestsAreChecked sends.
func requestChecks() []requestCheck {
	big := bytes.Repeat([]byte("a"), protocol.MaxSessionLogChunk+1)

	return []requestCheck{
		{"step name with a capital", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "Init"), nil)
		}, protocol.ErrorInvalid},
		{"step name with a leading dash", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "-init"), nil)
		}, protocol.ErrorInvalid},
		{"step name with a NUL", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "init%00"), nil)
		}, protocol.ErrorInvalid},
		{"step name with a CR", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "init%0D"), nil)
		}, protocol.ErrorInvalid},
		{"step name with an LF", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "init%0A"), nil)
		}, protocol.ErrorInvalid},
		{"step name with an encoded slash", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepBegin, "a%2Fb"), nil)
		}, protocol.ErrorInvalid},
		{"step name of an end with a NUL", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepEnd, "init%00"), protocol.StepEnd{
				ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			})
		}, protocol.ErrorInvalid},
		{"step name of a chunk with a CR", func(l *launcher) lcall {
			return l.upload(strings.NewReplacer("{step}", "init%0D", "{seq}", "0").Replace(protocol.PathSessionLog),
				[]byte("x"))
		}, protocol.ErrorInvalid},
		{"step name of a chunk with an encoded slash", func(l *launcher) lcall {
			return l.upload(strings.NewReplacer("{step}", "a%2Fb", "{seq}", "0").Replace(protocol.PathSessionLog),
				[]byte("x"))
		}, protocol.ErrorInvalid},
		{"exit code above 255", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
				ExitCode: 256, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			})
		}, protocol.ErrorInvalid},
		{"negative number of chunks", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
				ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: -1, LogSHA256: "",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			})
		}, protocol.ErrorInvalid},
		{"log hash that is not a hash", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
				ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 1, LogSHA256: "nope",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			})
		}, protocol.ErrorInvalid},
		{"step end with no field that the server knows", func(l *launcher) lcall {
			return l.post(stepPath(protocol.PathSessionStepEnd, "init"), map[string]any{"exit": 1})
		}, protocol.ErrorInvalid},
		{
			"chunk number below 0",
			func(l *launcher) lcall { return l.upload("/runner/v1/session/steps/init/logs/-1", []byte("x")) },
			protocol.ErrorInvalid,
		},
		{"chunk number past the cap", func(l *launcher) lcall {
			return l.upload(logPath(protocol.MaxLogChunksPerStep), []byte("x"))
		}, protocol.ErrorInvalid},
		{"chunk number that is not a number", func(l *launcher) lcall {
			return l.upload("/runner/v1/session/steps/init/logs/one", []byte("x"))
		}, protocol.ErrorInvalid},
		{"chunk above one MiB", func(l *launcher) lcall { return l.upload(logPath(0), big) }, protocol.ErrorInvalid},
		{"finish reason with a control character", func(l *launcher) lcall {
			return l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     false,
					Message:       "line\x1b[31m",
					ResourcesLeft: nil,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			)
		}, protocol.ErrorInvalid},
		{"finish reason with a format character", func(l *launcher) lcall {
			return l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     false,
					Message:       "line\u202e",
					ResourcesLeft: nil,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			)
		}, protocol.ErrorInvalid},
		{"finish reason with a line separator", func(l *launcher) lcall {
			return l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     false,
					Message:       "line\u2028",
					ResourcesLeft: nil,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			)
		}, protocol.ErrorInvalid},
		{"finish reason that is too long", func(l *launcher) lcall {
			return l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     false,
					Message:       strings.Repeat("a", 2049),
					ResourcesLeft: nil,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			)
		}, protocol.ErrorInvalid},
		{"finish with a field in another letter case", func(l *launcher) lcall {
			return l.post(protocol.PathSessionFinish, map[string]any{"Succeeded": true})
		}, protocol.ErrorInvalid},
		{"finish with a JSON body above the body cap", func(l *launcher) lcall {
			return overBodyCap(
				l.post(
					protocol.PathSessionFinish,
					protocol.Finish{
						Succeeded:     true,
						Message:       "",
						ResourcesLeft: nil,
						LeaseLost:     false,
						UnstoredState: nil,
					},
				),
			)
		}, protocol.ErrorInvalid},
		{"step end with a JSON body above the body cap", func(l *launcher) lcall {
			return overBodyCap(l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
				ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			}))
		}, protocol.ErrorInvalid},
	}
}

// overBodyCap pads the JSON body of c with spaces to one byte above
// protocol.MaxBody. The body stays valid JSON, so only the body cap refuses it.
func overBodyCap(c lcall) lcall {
	c.body = append(c.body, bytes.Repeat([]byte(" "), protocol.MaxBody+1-len(c.body))...)

	return c
}

// TestSessionRequestsAreChecked proves the checks of the handler on a request
// of a valid session: each fails before the recorder or the claimer.
func TestSessionRequestsAreChecked(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range requestChecks() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, b)
				l := s.launch()

				l.expect(t, "request", tc.build(l), http.StatusBadRequest, tc.code)

				if got := s.jobs.called(); len(got) != 0 {
					t.Fatalf("a request that fails a check reached the recorder: %v", got)
				}

				if n := s.claimer.finished.Load(); n != 0 {
					t.Fatalf("a request that fails a check finished the phase %d times", n)
				}
			})
		}
	}
}

// TestLogChunkHashIsChecked proves the hash of an upload: a body that is not
// the signed body fails with bad-proof before the recorder stores a byte, and
// a header that is no SHA-256 fails with invalid.
func TestLogChunkHashIsChecked(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()

			// The proof and the header carry the hash of "signed"; the body is
			// another text.
			c := l.upload(logPath(0), []byte("signed"))
			c.body = []byte("tampered")

			status, body := l.do(c)
			if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof {
				t.Fatalf("tampered body = %d %s, want 401 bad-proof", status, body)
			}

			path := logPath(0)
			now := s.clock.now()
			sg := signing{
				subject:     l.id,
				key:         l.priv,
				at:          now,
				nonce:       newNonce(t),
				release:     "0.4.0",
				contentHash: "not-a-hash",
				server:      "",
			}

			status, body = s.sendSigned(http.MethodPut, path, []byte("x"), sum([]byte("x")), sg)
			if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
				t.Fatalf("header that is no hash = %d %s, want 400 invalid", status, body)
			}

			if got := s.jobs.called(); len(got) != 0 {
				t.Fatalf("a refused chunk reached the recorder: %v", got)
			}
		})
	}
}

// sendProved sends the call c of l with a session proof that it signs here, and
// returns the value of the proof header that it sent and the status.
func sendProved(t *testing.T, l *launcher, c lcall) (string, int) {
	t.Helper()

	proof := signedProof(t, &c)

	req, err := http.NewRequestWithContext(t.Context(), c.method, l.e.server.URL+c.path, bytes.NewReader(c.body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, c.release)
	req.Header.Set(protocol.HeaderProof, proof)

	if c.content != nil {
		req.Header.Set(protocol.HeaderContentSHA256, hex.EncodeToString(sum(c.content)))
	}

	status, _ := l.e.send(req)

	return proof, status
}

// proofSecrets returns the secrets of a proof header value: the whole value and
// its signature.
func proofSecrets(proof string) []string {
	_, sig, ok := strings.Cut(proof, "sig=")
	if !ok || sig == "" {
		return []string{proof}
	}

	return []string{proof, sig}
}

// writeSecrets sends a log chunk, a tampered log chunk and three finishes with
// the chunk and the reason, and returns the secrets of the proofs that it sent.
func writeSecrets(t *testing.T, l *launcher, chunk, reason string) []string {
	t.Helper()

	proof, status := sendProved(t, l, l.upload(logPath(0), []byte(chunk)))
	if status != http.StatusNoContent {
		t.Fatalf("chunk 0 = %d, want 204: the proof must be valid", status)
	}

	secrets := proofSecrets(proof)

	tampered := l.upload(logPath(1), []byte(chunk))
	tampered.body = []byte("tampered " + chunk)
	l.do(tampered)

	// A finish that is not valid, a finish, and a second finish.
	finishes := []struct {
		message string
		status  int
	}{
		{"bad\x00" + reason, http.StatusBadRequest},
		{reason, http.StatusNoContent},
		{reason, http.StatusConflict},
	}

	for _, f := range finishes {
		proof, status = sendProved(t, l, l.post(
			protocol.PathSessionFinish,
			protocol.Finish{
				Succeeded:     false,
				Message:       f.message,
				ResourcesLeft: nil,
				LeaseLost:     false,
				UnstoredState: nil,
			},
		))
		if status != f.status {
			t.Fatalf("finish %q = %d, want %d", f.message, status, f.status)
		}

		secrets = append(secrets, proofSecrets(proof)...)
	}

	return secrets
}

// TestSecretsNeverReachTheLog proves that the log the server writes holds none
// of the secrets that pass through a session: the handoff token, the session
// proof header values, the reason of a finish, and the content of a log chunk,
// also when the request fails.
func TestSecretsNeverReachTheLog(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			token := s.runner.handoff(s.work.Operation)

			const (
				chunkLine  = "line of output that a tool printed"
				reasonText = "the reason that a launcher gave"
			)

			x := s.newExchange(token)

			status, body := s.sendExchange(x)
			if status != http.StatusOK {
				t.Fatalf("exchange = %d %s, want 200", status, body)
			}

			var opened protocol.SessionResponse

			decode(t, body, &opened)

			// The exchange fails once more with the token, and once with a
			// replayed proof.
			s.sendExchange(x)
			s.sendExchange(s.newExchange(token))

			l := &launcher{e: s, id: opened.Session, pub: x.pub, priv: x.priv}

			// Valid, failed and refused writes that carry the secrets. Each
			// session proof header value is a secret too.
			secrets := append([]string{token, chunkLine, reasonText, hex.EncodeToString(x.priv.Seed())},
				writeSecrets(t, l, chunkLine, reasonText)...)

			logged := s.logs.String()
			for _, secret := range secrets {
				if strings.Contains(logged, secret) {
					t.Fatalf("the server log holds a secret: %q", secret)
				}
			}

			if logged == "" {
				t.Fatal("the server log is empty: the test does not prove anything")
			}
		})
	}
}

// auditedReplica is replica that returns the audit log of the replica too, which
// is not the log of the first handler.
func (s *sessionEnv) auditedReplica(mutate func(cfg *runnerapi.Config)) (string, *testAudit) {
	s.t.Helper()

	var written *testAudit

	url := s.replica(func(cfg *runnerapi.Config) {
		if a, ok := cfg.Audit.(*testAudit); ok {
			written = a
		}

		mutate(cfg)
	})

	if written == nil {
		s.t.Fatal("the replica has no test audit log")
	}

	return url, written
}

// errLookup is the session store with a session lookup that answers err for
// every ID, known or not. It removes the refusal of the store for an unknown
// session, so that a case proves the check of the handler alone.
type errLookup struct {
	runner.SessionStore

	err error
}

func (l errLookup) Session(context.Context, string) (runner.Session, error) {
	return runner.Session{}, l.err
}

// TestStepEndSubjectBoundStandsAlone proves the bound check of the proof
// subject: a subject that is empty or longer than the bound answers 401
// bad-proof and writes one entry, also where the session lookup answers a lost
// claim for every ID. A subject over the bound has the reason subject-bound.
// An empty subject never reaches that check: the parse of the proof header
// refuses the empty field first, with the reason bad-proof-header. With the
// check removed, the answer for a subject over the bound is 409 claim-lost with
// the reason claim-lost, and the test fails.
func TestStepEndSubjectBoundStandsAlone(t *testing.T) {
	t.Parallel()

	subjects := []struct {
		name    string
		subject string
		why     string
	}{
		{name: "empty session ID", subject: "", why: "bad-proof-header"},
		{name: "session ID over the bound", subject: overBoundSessionID(), why: "subject-bound"},
	}

	for _, b := range wiringBackends() {
		for _, sc := range subjects {
			t.Run(b.name+"/"+sc.name, func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, b)
				l := s.launch()

				url, log := s.auditedReplica(func(cfg *runnerapi.Config) {
					cfg.Handoffs = errLookup{SessionStore: cfg.Handoffs, err: runner.ErrClaimLost}
				})

				c := lostEnd(l)
				c.subject = sc.subject

				status, body := l.do(via(c, url))
				if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof {
					t.Fatalf("end with the %s = %d %s, want 401 bad-proof", sc.name, status, body)
				}

				entries := log.endRefusals()
				if len(entries) != 1 || entries[0].Reason != sc.why {
					t.Fatalf("end refusal entries = %+v, want one with the reason %s", entries, sc.why)
				}
			})
		}
	}
}

// lostEnd sends an exit report of the step init under the session of l.
func lostEnd(l *launcher) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
		HelperDenials: nil, GitRefusals: nil,
	})
}

// checkUnverifiedEndRefusal checks that e is the entry of an exit report that
// the session layer refused before the proof: installation scope, denied,
// reason claim-lost, the session as a hash of 16 hex, the unverified mark, and
// no runner, claim, job or session ID.
func checkUnverifiedEndRefusal(t *testing.T, s *sessionEnv, l *launcher, e *audit.Entry) {
	t.Helper()

	if e.Namespace != audit.ServerScope || e.Outcome != audit.OutcomeDenied || e.Reason != "claim-lost" ||
		e.Action != "runner.step.end-refused" || e.JobID != "" || e.Subject == s.runner.id {
		t.Errorf("entry = %+v, want a denied claim-lost entry in the installation scope with no runner and no job", e)
	}

	hash := sha256Hex(l.id)[:16]
	if !holdsChange(*e, "session", hash) {
		t.Errorf("entry = %+v, want the change session = %s", e, hash)
	}

	if !holdsChange(*e, "sessionVerified", "false") {
		t.Errorf("entry = %+v, want the change sessionVerified = false", e)
	}

	text := fmt.Sprintf("%+v", *e)

	for _, secret := range []string{l.id, s.runner.id, s.work.Operation} {
		if secret != "" && containsText(text, secret) {
			t.Errorf("entry holds %q: %s", secret, text)
		}
	}
}

// containsText reports whether text holds part.
func containsText(text, part string) bool {
	for i := 0; i+len(part) <= len(text); i++ {
		if text[i:i+len(part)] == part {
			return true
		}
	}

	return false
}

// TestStepEndLostClaimAuditedUnverified proves that an exit report under a
// claim that a takeover ended, or whose lease passed, answers 409 claim-lost
// and writes one unverified entry. With the call of recordUnverifiedEndRefusal
// removed, no entry exists.
func TestStepEndLostClaimAuditedUnverified(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		lose func(s *sessionEnv)
	}{
		{name: "takeover", lose: func(s *sessionEnv) { s.takeOver() }},
		{name: "expired lease", lose: func(s *sessionEnv) { s.lapse(s.work.Operation) }},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				tc.lose(s)

				l.expect(t, "end under a lost claim", lostEnd(l), http.StatusConflict, protocol.ErrorClaimLost)

				entries := log.endRefusals()
				if len(entries) != 1 {
					t.Fatalf("end refusal entries = %+v, want 1", entries)
				}

				checkUnverifiedEndRefusal(t, s, l, &entries[0])
			})
		}
	}
}

// TestStepEndRefusalEntryHasNoTokenText proves that the entry of a refusal
// before the proof holds the session ID only as a hash and holds no token
// text. With the raw ID in the entry, the test fails. A session ID that is
// empty or longer than the bound gets one entry with the reason subject-bound,
// with no session hash and no raw subject text.
func TestStepEndRefusalEntryHasNoTokenText(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.takeOver()

			c := lostEnd(l)
			l.expect(t, "end under a lost claim", c, http.StatusConflict, protocol.ErrorClaimLost)

			entries := log.endRefusals()
			if len(entries) != 1 {
				t.Fatalf("end refusal entries = %+v, want 1", entries)
			}

			text := fmt.Sprintf("%+v", entries[0])
			for _, secret := range []string{l.id, hostileToken} {
				if containsText(text, secret) {
					t.Errorf("entry holds %q: %s", secret, text)
				}
			}
		})

		runRefusedSubjects(t, b)
	}
}

// runRefusedSubjects runs the cases of TestStepEndRefusalEntryHasNoTokenText
// with a session ID that is empty or longer than the bound: each answers 401
// bad-proof and writes one entry, no session hash and no raw subject text. The
// reason is subject-bound for a subject over the bound, and bad-proof-header for
// an empty subject, which the parse of the header refuses first.
func runRefusedSubjects(t *testing.T, b backend) {
	t.Helper()

	subjects := []struct {
		name    string
		subject string
		why     string
	}{
		{name: "empty session ID", subject: "", why: "bad-proof-header"},
		{name: "session ID over the bound", subject: overBoundSessionID(), why: "subject-bound"},
	}

	for _, sc := range subjects {
		t.Run(b.name+"/"+sc.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.takeOver()

			c := lostEnd(l)
			c.subject = sc.subject

			status, body := l.do(c)
			if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof {
				t.Fatalf("end with the %s = %d %s, want 401 bad-proof", sc.name, status, body)
			}

			checkRefusedSubjectEntry(t, log.endRefusals(), sc.why, sc.subject)
		})
	}
}

// checkRefusedSubjectEntry checks that entries is one entry with the reason
// why, with no session hash and no text of the raw subject.
func checkRefusedSubjectEntry(t *testing.T, entries []audit.Entry, why, subject string) {
	t.Helper()

	if len(entries) != 1 || entries[0].Reason != why {
		t.Fatalf("end refusal entries = %+v, want one with the reason %s", entries, why)
	}

	if _, ok := changeValue(entries[0], "session"); ok {
		t.Errorf("entry = %+v, want no session hash", entries[0])
	}

	if subject != "" && containsText(fmt.Sprintf("%+v", entries[0]), subject) {
		t.Errorf("entry holds the raw subject: %+v", entries[0])
	}
}

// overBoundSessionID returns a session ID of one byte more than the bound of 128 bytes.
func overBoundSessionID() string {
	return runner.SessionIDPrefix + strings.Repeat("a", 129-len(runner.SessionIDPrefix))
}

// TestStepEndLostClaimFloodBounded proves the denial limiter: many reports from
// one client in one window answer 409 each and write one entry, and the next
// window writes one entry with the count of the others. With the limiter
// removed, each report writes an entry.
func TestStepEndLostClaimFloodBounded(t *testing.T) {
	t.Parallel()

	const (
		window = time.Minute
		floods = 12
	)

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			clock := newFakeClock()
			limiter := denylimit.New(denylimit.Config{
				Window: window, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: clock.Now,
			})

			s, log := newAuditedSessionEnv(t, b, limiter)
			l := s.launch()

			s.takeOver()

			for range floods {
				l.expect(t, "end under a lost claim", lostEnd(l), http.StatusConflict, protocol.ErrorClaimLost)
			}

			if entries := log.endRefusals(); len(entries) != 1 {
				t.Fatalf("entries after %d reports in one window = %d, want 1", floods, len(entries))
			}

			clock.Advance(window + time.Second)
			l.expect(t, "end in the next window", lostEnd(l), http.StatusConflict, protocol.ErrorClaimLost)

			entries := log.endRefusals()
			if len(entries) < 2 {
				t.Fatalf("entries after the next window = %d, want at least 2", len(entries))
			}

			if !slices.ContainsFunc(entries, func(e audit.Entry) bool {
				return holdsChange(e, "suppressed", strconv.Itoa(floods-1))
			}) {
				t.Fatalf("entries = %+v, want one that counts %d suppressed reports", entries, floods-1)
			}
		})
	}
}

// failingServerAudit refuses each installation-scope append.
type failingServerAudit struct{ *testAudit }

func (failingServerAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errStoreDown
}

// failServerAppends wraps the test audit log a so that each installation-scope
// append fails.
func failServerAppends(t *testing.T, a audit.Store) failingServerAudit {
	t.Helper()

	inner, ok := a.(*testAudit)
	if !ok {
		t.Fatal("the handler has no test audit log")
	}

	return failingServerAudit{inner}
}

// TestStepEndRefusalStandsWhenAuditFails proves that a failed append does not
// change the answer (409 claim-lost, no panic), is counted, and does not put
// the text of the store error in the response.
func TestStepEndRefusalStandsWhenAuditFails(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			failures := new(atomic.Int32)

			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Audit = failServerAppends(t, cfg.Audit)
				cfg.OnAuditFailure = func() { failures.Add(1) }
			})
			l := s.launch()

			s.takeOver()

			status, body := l.do(lostEnd(l))
			if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorClaimLost {
				t.Fatalf("end under a lost claim = %d %s, want 409 claim-lost", status, body)
			}

			if containsText(string(body), hostileToken) {
				t.Errorf("response holds the text of the store error: %s", body)
			}

			if entries := log.endRefusals(); len(entries) != 0 {
				t.Fatalf("entries = %+v, want none after a failed append", entries)
			}

			// The refusal writes two entries, the entry of the step-end route and
			// the entry of the shared session check, and each failed append counts.
			if n := failures.Load(); n != 2 {
				t.Fatalf("failures counted = %d, want 2", n)
			}
		})
	}
}

// TestOtherRoutesWriteNoStepEndRefusal proves that a request that the session
// layer refuses before the proof check, or at it, on a route that is not the
// step-end route writes no entry of the action runner.step.end-refused. With
// the check of the route in recordPreProofEndRefusal removed, each case writes
// a false entry.
func TestOtherRoutesWriteNoStepEndRefusal(t *testing.T) {
	t.Parallel()

	otherKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

	cases := []struct {
		name   string
		change func(c *lcall)
		status int
		code   string
	}{
		{"no release header", func(c *lcall) { c.release = "-" }, http.StatusBadRequest, protocol.ErrorInvalid},
		{
			"signature of another key", func(c *lcall) { c.key = otherKey },
			http.StatusUnauthorized, protocol.ErrorBadProof,
		},
		{
			"unknown session", func(c *lcall) { c.subject = runner.SessionIDPrefix + "unknown" },
			http.StatusUnauthorized, protocol.ErrorBadProof,
		},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				c := l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil)
				tc.change(&c)

				status, body := l.do(c)
				if status != tc.status || errorCode(t, body) != tc.code {
					t.Fatalf("answer = %d %s, want %d %s", status, body, tc.status, tc.code)
				}

				if entries := log.endRefusals(); len(entries) != 0 {
					t.Fatalf("end refusal entries = %+v, want none for a refusal on the step begin route", entries)
				}
			})
		}
	}
}

// cancelAfterLookup is a session store that, once armed, cancels the request
// after the lookup of the session, then waits until the server sees the
// cancellation. The proof then passes and the handler runs with a context that
// is done.
type cancelAfterLookup struct {
	runner.SessionStore

	armed    *atomic.Bool
	canceled *atomic.Bool
	cancel   context.CancelFunc
}

func (c cancelAfterLookup) Session(ctx context.Context, id string) (runner.Session, error) {
	sess, err := c.SessionStore.Session(ctx, id)
	if err != nil || !c.armed.Load() {
		return sess, err
	}

	c.cancel()

	select {
	case <-ctx.Done():
		c.canceled.Store(true)
	case <-time.After(5 * time.Second):
	}

	return sess, nil
}

// sendCancelable sends the signed step-end request of l with a body that is not
// valid, with the context ctx. The request ends in an error when ctx is done.
func sendCancelable(ctx context.Context, s *sessionEnv, l *launcher) {
	s.t.Helper()

	path := stepPath(protocol.PathSessionStepEnd, "init")
	raw := encodeBody(s.t, map[string]any{"unknown": 1})
	at := s.clock.now()
	nonce := newNonce(s.t)

	proof := runner.Proof{Subject: l.id, At: at, Nonce: nonce, Signature: nil}
	proof.Signature = ed25519.Sign(l.priv, runner.ProofInput(proof, runner.Signed{
		Method: http.MethodPost, PathQuery: path, BodySHA256: sum(raw),
	}))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.server.URL+path, bytes.NewReader(raw))
	if err != nil {
		s.t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, "0.4.0")
	req.Header.Set(protocol.HeaderProof, fmt.Sprintf("v1 sub=%s t=%d n=%s sig=%s", l.id, at.UnixMilli(), nonce,
		base64.RawURLEncoding.EncodeToString(proof.Signature)))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}

	if err = resp.Body.Close(); err != nil {
		s.t.Logf("close answer body: %v", err)
	}
}

// waitEndRefusal returns when log holds an end refusal entry, or fails the test
// after a bound of 5 seconds. The test context does not end while the test
// body runs, so it cannot bound the wait.
func waitEndRefusal(t *testing.T, log *testAudit) {
	t.Helper()

	deadline := time.After(5 * time.Second)

	for len(log.endRefusals()) == 0 {
		select {
		case <-deadline:
			t.Fatal("no end refusal entry 5 seconds after the canceled request")
		case <-t.Context().Done():
			t.Fatal("no end refusal entry after the canceled request")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestStepEndRefusalSurvivesACanceledRequest proves that the entry of an exit
// report with a body that is not valid keeps its job and its namespace when the
// client cancels the request before the handler reads the runner and the
// claim. With the context of those reads not cut from the request, the reads
// fail and the entry has no job and no namespace.
func TestStepEndRefusalSurvivesACanceledRequest(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			reqCtx, cancel := context.WithCancel(t.Context())
			defer cancel()

			armed, canceled := new(atomic.Bool), new(atomic.Bool)

			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Handoffs = cancelAfterLookup{
					SessionStore: cfg.Handoffs, armed: armed, canceled: canceled, cancel: cancel,
				}
			})
			l := s.launch()

			armed.Store(true)
			sendCancelable(reqCtx, s, l)

			waitEndRefusal(t, log)

			if !canceled.Load() {
				t.Fatal("the server did not see the cancellation: the test does not prove the entry")
			}

			checkEndRefusalOf(t, s, log, "invalid", "init")

			if e := log.endRefusals()[0]; e.Namespace == "" || e.Namespace == audit.ServerScope {
				t.Fatalf("entry = %+v, want the namespace of the runner", e)
			}
		})
	}
}

// preProofCase is one refusal of the step-end route before the proof check, or
// at it.
type preProofCase struct {
	name string
	// why is the reason of the entry.
	why string
	// hashed is true when the entry holds the hash of the session ID.
	hashed bool
	// subject is the session ID of the proof; empty is the ID of the session.
	subject string
	// lookup, when set, is the error of the session lookup of the server.
	lookup error
	// call changes the request.
	call func(c *lcall)
	// send, when set, sends the request itself.
	send func(s *sessionEnv, l *launcher) (int, []byte)
	// status and code are the answer, which the entry does not change.
	status int
	code   string
}

// preProofCases returns one case for each reason of the closed class, in the
// order of the route.
func preProofCases() []preProofCase {
	otherKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

	badHeader := func(s *sessionEnv, l *launcher) (int, []byte) {
		req, err := http.NewRequestWithContext(s.t.Context(), http.MethodPost,
			s.server.URL+stepPath(protocol.PathSessionStepEnd, "init"), strings.NewReader("{}"))
		if err != nil {
			s.t.Fatalf("request: %v", err)
		}

		req.Header.Set(protocol.HeaderRelease, "0.4.0")
		req.Header.Set(protocol.HeaderProof, "v1 sub="+l.id)

		return s.send(req)
	}

	// cutBody sends a request whose body is shorter than its Content-Length and
	// then closes its side of the connection, so that the read of the body on the
	// server fails.
	return []preProofCase{
		newPreProofCase("no release header", "release", http.StatusBadRequest, protocol.ErrorInvalid).
			withCall(func(c *lcall) { c.release = "-" }),
		newPreProofCase("body cut before its length", "body-unreadable", http.StatusBadRequest, protocol.ErrorInvalid).
			withSend(sendCutBody),
		newPreProofCase("body over the bound", "body-too-large", http.StatusBadRequest, protocol.ErrorInvalid).
			withCall(func(c *lcall) { c.body = bytes.Repeat([]byte{'a'}, protocol.MaxBody+1) }),
		newPreProofCase("proof header not valid", "bad-proof-header", http.StatusUnauthorized, protocol.ErrorBadProof).
			withSend(badHeader),
		newPreProofCase("empty session ID", "bad-proof-header", http.StatusUnauthorized, protocol.ErrorBadProof).
			withSubject("-"),
		newPreProofCase("session ID over the bound", "subject-bound", http.StatusUnauthorized, protocol.ErrorBadProof).
			withSubject(overBoundSessionID()),
		newPreProofCase("unknown session", "unknown-session", http.StatusUnauthorized, protocol.ErrorBadProof).
			withSubject(runner.SessionIDPrefix + "unknown").withLookup(runner.ErrNotFound).withHash(),
		newPreProofCase("lost claim", "claim-lost", http.StatusConflict, protocol.ErrorClaimLost).
			withLookup(runner.ErrClaimLost).withHash(),
		newPreProofCase("retired runner", "retired", http.StatusForbidden, protocol.ErrorRetired).
			withLookup(runner.ErrRetired).withHash(),
		newPreProofCase("lookup fails", "unavailable", http.StatusInternalServerError, protocol.ErrorUnavailable).
			withLookup(errStoreDown).withHash(),
		newPreProofCase("signature of another key", "bad-proof", http.StatusUnauthorized, protocol.ErrorBadProof).
			withCall(func(c *lcall) { c.key = otherKey }).withHash(),
	}
}

// sendCutBody sends a step-end request whose body is shorter than its
// Content-Length and then closes its side of the connection, so that the read
// of the body on the server fails.
func sendCutBody(s *sessionEnv, l *launcher) (int, []byte) {
	s.t.Helper()

	host := strings.TrimPrefix(s.server.URL, "http://")

	var dialer net.Dialer

	conn, err := dialer.DialContext(s.t.Context(), "tcp", host)
	if err != nil {
		s.t.Fatalf("dial: %v", err)
	}

	defer func() {
		if cerr := conn.Close(); cerr != nil {
			s.t.Logf("close: %v", cerr)
		}
	}()

	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		s.t.Fatalf("connection is %T, want a TCP connection", conn)
	}

	head := "POST " + stepPath(protocol.PathSessionStepEnd, "init") + " HTTP/1.1\r\nHost: " + host +
		"\r\n" + protocol.HeaderRelease + ": 0.4.0\r\n" + protocol.HeaderProof + ": v1 sub=" + l.id +
		"\r\nContent-Length: 100\r\n\r\n{}"
	if _, err = tcp.Write([]byte(head)); err != nil {
		s.t.Fatalf("write: %v", err)
	}

	if err = tcp.CloseWrite(); err != nil {
		s.t.Fatalf("close write: %v", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(tcp), nil)
	if err != nil {
		s.t.Fatalf("read answer: %v", err)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatalf("read answer body: %v", err)
	}

	if err = resp.Body.Close(); err != nil {
		s.t.Fatalf("close answer body: %v", err)
	}

	return resp.StatusCode, body
}

func newPreProofCase(name, why string, status int, code string) preProofCase {
	return preProofCase{
		name: name, why: why, hashed: false, subject: "", lookup: nil, call: nil, send: nil, status: status, code: code,
	}
}

func (c preProofCase) withHash() preProofCase { c.hashed = true; return c }

func (c preProofCase) withSubject(s string) preProofCase { c.subject = s; return c }

func (c preProofCase) withLookup(err error) preProofCase { c.lookup = err; return c }

func (c preProofCase) withCall(f func(c *lcall)) preProofCase { c.call = f; return c }

func (c preProofCase) withSend(f func(s *sessionEnv, l *launcher) (int, []byte)) preProofCase {
	c.send = f

	return c
}

// sendPreProof sends the end report of tc under the session of l, to a server
// whose session lookup fails as tc says. It returns the audit log that gets the
// entry: log, or the log of the replica for a case with a failing lookup.
func sendPreProof(s *sessionEnv, l *launcher, tc *preProofCase, log *testAudit) (int, []byte, *testAudit) {
	s.t.Helper()

	if tc.send != nil {
		status, body := tc.send(s, l)

		return status, body, log
	}

	c := lostEnd(l)

	switch tc.subject {
	case "":
	case "-":
		c.subject = ""
	default:
		c.subject = tc.subject
	}

	if tc.call != nil {
		tc.call(&c)
	}

	if tc.lookup == nil {
		status, body := l.do(c)

		return status, body, log
	}

	url, replicaLog := s.auditedReplica(func(cfg *runnerapi.Config) {
		cfg.Handoffs = errLookup{SessionStore: cfg.Handoffs, err: tc.lookup}
	})

	status, body := l.do(via(c, url))

	return status, body, replicaLog
}

// TestStepEndPreProofRefusalsAudited proves that each refusal of the step-end
// route before the proof check, or at it, answers as before and writes one
// unverified entry with its own reason, and that the session hash is in the
// entry only where a subject is inside the bounds. With the record call of a
// reason removed, the row of that reason fails.
func TestStepEndPreProofRefusalsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range preProofCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				status, body, written := sendPreProof(s, l, &tc, log)
				if status != tc.status || errorCode(t, body) != tc.code {
					t.Fatalf("answer = %d %s, want %d %s", status, body, tc.status, tc.code)
				}

				entries := written.endRefusals()
				if len(entries) != 1 {
					t.Fatalf("end refusal entries = %+v, want 1", entries)
				}

				checkPreProofEntry(t, s, l, &tc, &entries[0])
			})
		}
	}
}

// checkPreProofEntry checks the shape of the entry of tc: installation scope,
// denied, the reason, no runner, claim or job, the unverified mark, the hash of
// the session ID only where tc says so, and no token text.
func checkPreProofEntry(t *testing.T, s *sessionEnv, l *launcher, tc *preProofCase, e *audit.Entry) {
	t.Helper()

	if !isUnverifiedEnd(e, tc.why) || e.Subject == s.runner.id {
		t.Errorf("entry = %+v, want a denied %s entry in the installation scope with no runner and no job", e, tc.why)
	}

	if !holdsChange(*e, "reason", tc.why) || !holdsChange(*e, "sessionVerified", "false") {
		t.Errorf("entry = %+v, want the changes reason = %s and sessionVerified = false", e, tc.why)
	}

	subject := l.id
	if tc.subject != "" && tc.subject != "-" {
		subject = tc.subject
	}

	checkPreProofHash(t, tc, e, subject)

	text := fmt.Sprintf("%+v", *e)

	for _, secret := range []string{l.id, subject, s.runner.id, s.work.Operation, hostileToken} {
		if secret != "" && containsText(text, secret) {
			t.Errorf("entry holds %q: %s", secret, text)
		}
	}
}

// isUnverifiedEnd reports whether e is a denied entry of the action
// runner.step.end-refused with the reason why, in the installation scope, with
// no job.
func isUnverifiedEnd(e *audit.Entry, why string) bool {
	inScope := e.Namespace == audit.ServerScope && e.Object == audit.ServerScope.String()
	denied := e.Outcome == audit.OutcomeDenied && e.Reason == why && e.Action == "runner.step.end-refused"

	return inScope && denied && e.JobID == ""
}

// checkPreProofHash checks that e holds the hash of subject when tc says so,
// and holds no hash otherwise.
func checkPreProofHash(t *testing.T, tc *preProofCase, e *audit.Entry, subject string) {
	t.Helper()

	hash, ok := changeValue(*e, "session")
	if tc.hashed && (!ok || hash != sha256Hex(subject)[:16]) {
		t.Errorf("entry = %+v, want the change session = %s", e, sha256Hex(subject)[:16])
	}

	if !tc.hashed && ok {
		t.Errorf("entry = %+v, want no session hash", e)
	}
}

// TestStepEndPreProofFloodBounded proves the denial limiter for a refusal
// before the proof check: many refusals of one reason from one client in one
// window answer as before and write one entry, and the next window writes one
// entry with the count of the others. With the limiter removed, each refusal
// writes an entry.
func TestStepEndPreProofFloodBounded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			floodPreProof(t, b)
		})
	}
}

// floodPreProof is the case of TestStepEndPreProofFloodBounded on one backend.
func floodPreProof(t *testing.T, b backend) {
	t.Helper()

	const (
		window = time.Minute
		floods = 12
	)

	clock := newFakeClock()
	limiter := denylimit.New(denylimit.Config{
		Window: window, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: clock.Now,
	})

	s, log := newAuditedSessionEnv(t, b, limiter)
	l := s.launch()

	noRelease := lostEnd(l)
	noRelease.release = "-"

	for range floods {
		l.expect(t, "end with no release", noRelease, http.StatusBadRequest, protocol.ErrorInvalid)
	}

	if entries := log.endRefusals(); len(entries) != 1 {
		t.Fatalf("entries after %d refusals in one window = %d, want 1", floods, len(entries))
	}

	// A refusal of another reason has its own key, so the limit of one reason
	// does not hide another.
	wrongKey := lostEnd(l)
	_, wrongKey.key = newKeyPair(t)

	l.expect(t, "end with another key", wrongKey, http.StatusUnauthorized, protocol.ErrorBadProof)

	if entries := log.endRefusals(); len(entries) != 2 {
		t.Fatalf("entries after a refusal of another reason = %d, want 2", len(entries))
	}

	clock.Advance(window + time.Second)
	l.expect(t, "end in the next window", noRelease, http.StatusBadRequest, protocol.ErrorInvalid)

	entries := log.endRefusals()
	if len(entries) < 3 {
		t.Fatalf("entries after the next window = %d, want at least 3", len(entries))
	}

	if !slices.ContainsFunc(entries, func(e audit.Entry) bool {
		return holdsChange(e, "suppressed", strconv.Itoa(floods-1))
	}) {
		t.Fatalf("entries = %+v, want one that counts %d suppressed refusals", entries, floods-1)
	}
}

// TestStepEndRefusalCleansClientAddress proves that the client address in the
// entry has no CR or LF and stays inside the bound, for an address in a
// forwarding header that is hostile or longer than the bound. The address reads
// as unknown, or as a clean address, and the refusal stands. The client library
// refuses a header value with CR or LF, and the server reads a client address
// as a parsed IP address only, so no request reaches the cleaning with such
// text. TestUnverifiedEndRefusalEntryCleansAddress and
// TestUnverifiedEndRefusalKeyBoundsAddress send hostile addresses to the
// cleaning directly.
func TestStepEndRefusalCleansClientAddress(t *testing.T) {
	t.Parallel()

	addresses := []struct {
		name string
		set  func(h http.Header)
	}{
		{name: "text after the address", set: func(h http.Header) { h.Set("X-Forwarded-For", "10.0.0.1 forged: yes") }},
		{name: "over the bound", set: func(h http.Header) { h.Set("X-Forwarded-For", strings.Repeat("1", 300)) }},
		{name: "forwarded token", set: func(h http.Header) { h.Set("Forwarded", "for=\"10.0.0.1;forged\"") }},
	}

	for _, b := range wiringBackends() {
		for _, a := range addresses {
			t.Run(b.name+"/"+a.name, func(t *testing.T) {
				t.Parallel()

				sendWithAddress(t, b, a.set)
			})
		}
	}
}

// sendWithAddress sends an end report with no release and the address headers
// that set writes, and checks the answer and the source address of the entry.
func sendWithAddress(t *testing.T, b backend, set func(h http.Header)) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		s.server.URL+stepPath(protocol.PathSessionStepEnd, "init"), strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	set(req.Header)

	status, body := s.send(req)
	if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
		t.Fatalf("end with no release = %d %s, want 400 invalid", status, body)
	}

	entries := log.endRefusals()
	if len(entries) != 1 {
		t.Fatalf("end refusal entries = %+v, want 1", entries)
	}

	if ip := entries[0].SourceIP; strings.ContainsAny(ip, "\r\n") || len(ip) > 128 {
		t.Errorf("source address = %q, want no CR or LF and at most 128 bytes", ip)
	}
}

// TestCheckSessionRefusesEmptySubjectAlone proves the empty half of the bound
// check of the proof subject, alone. The proof header has the form of a proof
// and no sub= field, so the parse of the header passes with an empty subject,
// and the session lookup answers a lost claim for every ID. The check answers
// bad-proof and writes one entry with the reason subject-bound. With the empty
// half of the check removed, the call reaches the lookup and answers
// claim-lost, and the test fails.
func TestCheckSessionRefusesEmptySubjectAlone(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Handoffs = errLookup{SessionStore: cfg.Handoffs, err: runner.ErrClaimLost}
			})

			err := runnerapi.CheckSessionEmptySubject(t.Context(), s.handler)
			if !isError(err, runner.ErrBadProof) || isError(err, runner.ErrClaimLost) {
				t.Fatalf("check with an empty subject = %v, want bad-proof and no claim-lost", err)
			}

			entries := log.endRefusals()
			if len(entries) != 1 || entries[0].Reason != "subject-bound" {
				t.Fatalf("end refusal entries = %+v, want one with the reason subject-bound", entries)
			}
		})
	}
}

// failingBody is a request body whose read fails, as a body that the client
// stops in the middle.
type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errStoreDown }

// TestStepEndUnreadableBodyAudited proves that a step-end body that cannot be
// read at all is refused as an invalid request and writes one unverified entry
// with the reason body-unreadable, not body-too-large.
func TestStepEndUnreadableBodyAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)

			err := runnerapi.SignedHashOfStepEnd(t.Context(), s.handler, failingBody{})
			if !isError(err, runner.ErrInvalid) {
				t.Fatalf("signed hash of an unreadable body = %v, want invalid", err)
			}

			if containsText(fmt.Sprint(err), errStoreDown.Error()) {
				t.Errorf("error holds the text of the read error: %v", err)
			}

			entries := log.endRefusals()
			if len(entries) != 1 || !isUnverifiedEnd(&entries[0], "body-unreadable") {
				t.Fatalf("end refusal entries = %+v, want one unverified body-unreadable entry", entries)
			}
		})
	}
}

// failingGetOperations is a durable.Store whose Get fails with errStoreDown
// once fail is set, as a store that does not answer the read of the phase.
type failingGetOperations struct {
	durable.Store

	fail *atomic.Bool
}

func (o failingGetOperations) Get(ctx context.Context, id durable.ID) (durable.Operation, error) {
	if o.fail.Load() {
		return durable.Operation{}, errStoreDown
	}

	op, err := o.Store.Get(ctx, id)
	if err != nil {
		return op, fmt.Errorf("get: %w", err)
	}

	return op, nil
}

// TestStepEndPhaseLookupFailureAuditedUnavailable proves that a failure of the
// phase lookup that is not a lost claim refuses the report as before and writes
// one entry with the reason unavailable and the step label. With the audit call
// of that branch removed, the test finds no entry.
func TestStepEndPhaseLookupFailureAuditedUnavailable(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			fail := &atomic.Bool{}
			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Operations = failingGetOperations{Store: cfg.Operations, fail: fail}
			})
			l := s.launch()

			fail.Store(true)

			status, body := l.do(lostEnd(l))
			if status != http.StatusInternalServerError || errorCode(t, body) != protocol.ErrorUnavailable {
				t.Fatalf("end with a failing phase lookup = %d %s, want 500 unavailable", status, body)
			}

			if containsText(string(body), hostileToken) {
				t.Errorf("response holds the text of the store error: %s", body)
			}

			checkEndRefusalOf(t, s, log, "unavailable", "init")
		})
	}
}

// countEntries returns the installation-scope entries of the audit log that
// stand for refusals that the limiter did not record one by one.
func (a *testAudit) countEntries() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Action == "denials:suppressed" {
			out = append(out, a.entries[i])
		}
	}

	return out
}

// TestStepEndUnverifiedFloodWritesCountEntry proves the overflow of the denial
// limiter for an unverified refusal: the table holds one key, so a refusal of a
// second reason joins the aggregate and writes one count entry for the rest
// instead of an entry of its own. Each answer stands. With the overflow branch
// removed, the refusals write entries of their own and no count entry exists.
func TestStepEndUnverifiedFloodWritesCountEntry(t *testing.T) {
	t.Parallel()

	const floods = 6

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			clock := newFakeClock()
			limiter := denylimit.New(denylimit.Config{
				Window: time.Minute, MaxKeys: 1, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: clock.Now,
			})

			s, log := newAuditedSessionEnv(t, b, limiter)
			l := s.launch()

			noRelease := lostEnd(l)
			noRelease.release = "-"

			l.expect(t, "end with no release", noRelease, http.StatusBadRequest, protocol.ErrorInvalid)

			wrongKey := lostEnd(l)
			_, wrongKey.key = newKeyPair(t)

			for range floods {
				l.expect(t, "end with another key", wrongKey, http.StatusUnauthorized, protocol.ErrorBadProof)
			}

			if counts := log.countEntries(); len(counts) != 1 {
				t.Fatalf("count entries = %+v, want 1 for the %d refusals of the second reason", counts, floods)
			}

			// The refusals of the second reason have no entry of their own.
			entries := log.endRefusals()
			if len(entries) != 1 || entries[0].Reason != "release" {
				t.Fatalf("end refusal entries = %+v, want only the entry of the first reason", entries)
			}
		})
	}
}

// stepUserRefusalRows is one row for each class of the table of reasons of the
// step user in the session exchange. A leading zero is not JSON, and a key that
// comes twice in the step user makes the body ambiguous, so the strict decoder
// refuses the whole body first, with the reason body-decode. The tokenizer never
// sees the leading zero: the table test of the tokenizer in pkg/runner holds
// that row.
func stepUserRefusalRows() []struct{ name, raw, reason string } {
	return []struct{ name, raw, reason string }{
		{"null", `null`, "step-user-null"},
		{"an empty object", `{}`, "step-user-empty"},
		{"an array", `[3000, 3000]`, "step-user-type"},
		{"a string", `"3000"`, "step-user-type"},
		{"a key groups", `{"uid": 1, "gid": 1, "groups": [0]}`, "step-user-key-unknown"},
		{"a key twice", `{"uid": 1, "uid": 2, "gid": 1}`, "body-decode"},
		{"a key missing", `{"uid": 3000}`, "step-user-key-missing"},
		{"a nested object", `{"uid": {"n": 1}, "gid": 1}`, "step-user-nested"},
		{"a minus sign", `{"uid": -1, "gid": 1}`, "step-user-sign"},
		{"a fraction", `{"uid": 3000.0, "gid": 1}`, "step-user-fraction"},
		{"an exponent", `{"uid": 3e3, "gid": 1}`, "step-user-exponent"},
		{"a string value", `{"uid": "3000", "gid": 1}`, "step-user-not-number"},
		{"4294967295", `{"uid": 4294967295, "gid": 1}`, "step-user-range"},
		{"user 0", `{"uid": 0, "gid": 3000}`, "step-user-invalid"},
		{"group 0", `{"uid": 3000, "gid": 0}`, "step-user-invalid"},
	}
}

// TestSessionRefusesABadStepUser proves that each class of a bad stepUser gives
// 400 with the code invalid, no session, and one runner.session.refused entry
// with the fixed reason and no part of the raw text.
//
// Removal test: remove the tokenizer, and the row with the key groups gives a
// session.
func TestSessionRefusesABadStepUser(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range stepUserRefusalRows() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, everyRefusalLimiter())
				x := s.newExchange(s.runner.handoff(s.work.Operation))
				x.stepUser = json.RawMessage(tc.raw)

				requireStepUserRefusal(t, s, log, &x, tc.reason)
			})
		}
	}
}

// requireStepUserRefusal sends the exchange x and checks the refusal of the
// step user: 400 with the code invalid, one entry with the reason, no step user
// entry, and no part of the raw text in an entry.
func requireStepUserRefusal(t *testing.T, s *sessionEnv, log *testAudit, x *exchange, reason string) {
	t.Helper()

	status, body := s.sendExchange(*x)
	if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
		t.Fatalf("exchange = %d %s, want 400 %s", status, body, protocol.ErrorInvalid)
	}

	requireHandoffRefusal(t, log, reason, protocol.PathSession, x)

	if entries := log.entriesOf(actionPhaseStepUserForTest); len(entries) != 0 {
		t.Fatalf("a refused step user wrote step user entries: %+v", entries)
	}

	raw := string(x.stepUser)

	entries := log.entriesOf(sessionRefusedAction)

	for i := range entries {
		if len(raw) > len("null") && strings.Contains(fmt.Sprintf("%+v", entries[i]), raw) {
			t.Fatalf("the entry holds the raw text %q: %+v", raw, entries[i])
		}
	}
}

// actionPhaseStepUserForTest is the action of the entry of a phase with a step
// user.
const actionPhaseStepUserForTest = "runner.phase.step-user"

// TestSessionRefusalOfTheProofComesFirst proves that a bad proof and a bad
// stepUser give the reason of the proof.
func TestSessionRefusalOfTheProofComesFirst(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, everyRefusalLimiter())
			x := s.newExchange(s.runner.handoff(s.work.Operation))
			x.stepUser = json.RawMessage(`{"uid": 1, "gid": 1, "groups": [0]}`)
			_, x.signer = newKeyPair(t)

			if status, body := s.sendExchange(x); status != http.StatusUnauthorized {
				t.Fatalf("exchange = %d %s, want 401", status, body)
			}

			entries := log.entriesOf(sessionRefusedAction)
			if len(entries) != 1 || strings.Contains(entries[0].Reason, "step-user") {
				t.Fatalf("entries = %+v, want one entry with the reason of the proof", entries)
			}
		})
	}
}

// TestSessionAcceptsAStepUser proves that a good stepUser opens a session and
// writes one runner.phase.step-user entry with the user and the group.
func TestSessionAcceptsAStepUser(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			x := s.newExchange(s.runner.handoff(s.work.Operation))
			x.stepUser = json.RawMessage(`{"uid": 3000, "gid": 3001}`)

			if status, body := s.sendExchange(x); status != http.StatusOK {
				t.Fatalf("exchange = %d %s, want 200", status, body)
			}

			entries := log.entriesOf(actionPhaseStepUserForTest)
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeSuccess || len(entries[0].Changes) != 2 ||
				entries[0].Changes[0].New != "3000" || entries[0].Changes[1].New != "3001" {
				t.Fatalf("entries = %+v, want one allowed entry with the user 3000 and the group 3001", entries)
			}
		})
	}
}

// TestSessionWithNoStepUserWritesNoEntry proves that an exchange with no
// stepUser writes no runner.phase.step-user entry.
func TestSessionWithNoStepUserWritesNoEntry(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)

			x := s.newExchange(s.runner.handoff(s.work.Operation))

			if status, body := s.sendExchange(x); status != http.StatusOK {
				t.Fatalf("exchange = %d %s, want 200", status, body)
			}

			if entries := log.entriesOf(actionPhaseStepUserForTest); len(entries) != 0 {
				t.Fatalf("no step user wrote entries: %+v", entries)
			}
		})
	}
}

// TestSessionRefusesAHostileStepUserKey proves that a duplicate stepUser key
// and a key that differs from stepUser in letter case only are refused at the
// strict decode of the body, with the reason body-decode. The key check behind
// it has its own direct test, TestTopLevelKeyReasonHostile.
func TestSessionRefusesAHostileStepUserKey(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name   string
		mutate func(raw []byte) []byte
		reason string
	}{
		{"a key twice", func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"stepUser":`), []byte(`"stepUser":{"uid":1,"gid":1},"stepUser":`), 1)
		}, "body-decode"},
		{"a key in another case", func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"stepUser":`), []byte(`"StepUser":`), 1)
		}, "body-decode"},
	}

	for _, b := range wiringBackends() {
		for _, tc := range rows {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, everyRefusalLimiter())
				x := s.newExchange(s.runner.handoff(s.work.Operation))
				x.stepUser = json.RawMessage(`{"uid": 3000, "gid": 3000}`)
				x.mutate = tc.mutate

				requireStepUserRefusal(t, s, log, &x, tc.reason)
			})
		}
	}
}

// TestSessionRefusesTrailingDataAfterTheBody proves that data after the first
// JSON value of the body is refused for a request that has a stepUser, at the
// strict decode of the body. The check after the loop of topLevelKeyReason has
// its own direct test, TestTopLevelKeyReasonHostile.
func TestSessionRefusesTrailingDataAfterTheBody(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, everyRefusalLimiter())
			x := s.newExchange(s.runner.handoff(s.work.Operation))
			x.stepUser = json.RawMessage(`{"uid": 3000, "gid": 3000}`)
			x.mutate = func(raw []byte) []byte { return append(raw, []byte(` {"stepUser": null}`)...) }

			requireStepUserRefusal(t, s, log, &x, "body-decode")
		})
	}
}

// runAsRow is one step end for the rules of runAs.
type runAsRow struct {
	name string
	// session is the stepUser of the session, or empty for none.
	session string
	// runAs is the raw runAs of the step end, or empty for none.
	runAs string
	// mutate changes the encoded body.
	mutate func(raw []byte) []byte
	status int
}

func runAsRows() []runAsRow {
	const step = `{"uid": 3000, "gid": 3000}`

	return []runAsRow{
		{"no step user and no runAs", "", "", nil, http.StatusNoContent},
		{"a step user and its runAs", step, step, nil, http.StatusNoContent},
		{"no step user and a runAs", "", step, nil, http.StatusBadRequest},
		{"no step user and runAs null", "", `null`, nil, http.StatusBadRequest},
		{"a step user and no runAs", step, "", nil, http.StatusBadRequest},
		{"a step user and another user", step, `{"uid": 3001, "gid": 3000}`, nil, http.StatusBadRequest},
		{"a step user and another group", step, `{"uid": 3000, "gid": 3001}`, nil, http.StatusBadRequest},
		{"a minus one", step, `{"uid": -1, "gid": 3000}`, nil, http.StatusBadRequest},
		{"4294967295", step, `{"uid": 4294967295, "gid": 3000}`, nil, http.StatusBadRequest},
		{"4294967296", step, `{"uid": 4294967296, "gid": 3000}`, nil, http.StatusBadRequest},
		{"a string", step, `"3000:3000"`, nil, http.StatusBadRequest},
		{"a fraction", step, `{"uid": 3000.0, "gid": 3000}`, nil, http.StatusBadRequest},
		{"an exponent", step, `{"uid": 3e3, "gid": 3000}`, nil, http.StatusBadRequest},
		{"a leading zero", step, step, func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"runAs":{"uid":3000`), []byte(`"runAs":{"uid":03000`), 1)
		}, http.StatusBadRequest},
		{"an unknown key", step, `{"uid": 3000, "gid": 3000, "groups": [0]}`, nil, http.StatusBadRequest},
		{"a key twice", step, step, func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"runAs":`), []byte(`"runAs":{"uid":1,"gid":1},"runAs":`), 1)
		}, http.StatusBadRequest},
		{"a key in another case", step, step, func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"runAs":`), []byte(`"RunAs":`), 1)
		}, http.StatusBadRequest},
	}
}

// TestStepEndRefusesABadRunAs proves the rules of runAs: a session with a step user
// needs the same runAs, a session with none accepts none, and each wrong value
// gives 400 with the code invalid, one denial entry, and no stored step end.
//
// Removal test: remove checkRunAs, and the rows with a step user and no runAs,
// and with another user, give 204.
func TestStepEndRefusesABadRunAs(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range runAsRows() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, everyRefusalLimiter())
				status := sendRunAsEnd(t, s, &tc)

				if status != tc.status {
					t.Fatalf("step end = %d, want %d", status, tc.status)
				}

				entries := log.entriesOf("runner.step.end-refused")
				if want := map[bool]int{true: 1, false: 0}[tc.status == http.StatusBadRequest]; len(entries) != want {
					t.Fatalf("denial entries = %+v, want %d", entries, want)
				}
			})
		}
	}
}

// sendRunAsEnd opens a session with the step user of the row, sends the step
// end of the row and returns the status.
func sendRunAsEnd(t *testing.T, s *sessionEnv, tc *runAsRow) int {
	t.Helper()

	var stepUser json.RawMessage
	if tc.session != "" {
		stepUser = json.RawMessage(tc.session)
	}

	l := s.launchAs(stepUser)
	now := time.Now().UTC()
	end := protocol.StepEnd{
		ExitCode: 0, StartedAt: now, FinishedAt: now, LogChunks: 0, LogSHA256: "",
		CleanupMode: protocol.CleanupPID1, SweepFailure: "", RunAs: nil,
		HelperDenials: nil, GitRefusals: nil,
	}

	if tc.runAs != "" {
		end.RunAs = json.RawMessage(tc.runAs)
	}

	call := l.post(stepPath(protocol.PathSessionStepEnd, "init"), end)
	if tc.mutate != nil {
		call.body = tc.mutate(call.body)
	}

	status, _ := l.do(call)

	return status
}

// CheckHandoffToken passes the check to the wrapped store.
func (l errLookup) CheckHandoffToken(ctx context.Context, sum string, kind runner.SessionKind, now time.Time) error {
	return forwardHandoffCheck(ctx, l.SessionStore, sum, kind, now)
}

// CheckHandoffToken passes the check to the wrapped store.
func (c cancelAfterLookup) CheckHandoffToken(
	ctx context.Context,
	sum string,
	kind runner.SessionKind,
	now time.Time,
) error {
	return forwardHandoffCheck(ctx, c.SessionStore, sum, kind, now)
}

// TestOperationSharedVolumeDeniedAudit proves that the refusals of the helper
// read of the shared volume reach the audit log: a step end that counts them
// writes one entry with the outcome denied that names each check.
func TestOperationSharedVolumeDeniedAudit(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			denials := []protocol.HelperDenial{
				{Reason: protocol.HelperDeniedSharedSymlink, Count: 1},
				{Reason: protocol.HelperDeniedSharedHardLink, Count: 1},
				{Reason: protocol.HelperDeniedSharedNotRegular, Count: 1},
				{Reason: protocol.HelperDeniedSharedTooLarge, Count: 2},
			}

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "end with shared read refusals", helperDenialEnd(l, denials), http.StatusNoContent, "")

			got := log.helperDenialEntries()
			if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied {
				t.Fatalf("helper denial entries = %+v, want 1 denied", got)
			}

			for _, want := range []string{
				"shared-symlink 1", "shared-hard-link 1", "shared-not-regular 1",
				"shared-too-large 2",
			} {
				if !strings.Contains(got[0].Reason, want) {
					t.Fatalf("entry reason = %q, want %q", got[0].Reason, want)
				}
			}
		})
	}
}

// checkHelperDenialEntry ends a step with denials and checks the one denied
// entry that names each reason and its count.
func checkHelperDenialEntry(t *testing.T, b backend, denials []protocol.HelperDenial, want ...string) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end with handoff refusals", helperDenialEnd(l, denials), http.StatusNoContent, "")

	got := log.helperDenialEntries()
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("helper denial entries = %+v, want 1 denied", got)
	}

	for _, w := range want {
		if !strings.Contains(got[0].Reason, w) {
			t.Fatalf("entry reason = %q, want %q", got[0].Reason, w)
		}
	}
}

// TestOperationHandoffSocketDeniedAudit proves that the refusals of the
// handoff socket reach the audit log: another user, a wrong key and a request
// outside a tool step.
func TestOperationHandoffSocketDeniedAudit(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			checkHelperDenialEntry(t, b, []protocol.HelperDenial{
				{Reason: protocol.HelperDeniedPeer, Count: 1},
				{Reason: protocol.HelperDeniedKey, Count: 3},
				{Reason: protocol.HelperDeniedStep, Count: 1},
			}, "peer 1", "key 3", "step 1")
		})
	}
}

// TestOperationStepCredentialsDeniedAudit proves the entry of a refused request
// for the credentials of a step that does not run: the request of a later
// step for the credential of an earlier step gets the reason step.
func TestOperationStepCredentialsDeniedAudit(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			checkHelperDenialEntry(t, b, []protocol.HelperDenial{{Reason: protocol.HelperDeniedStep, Count: 2}},
				"step 2")
		})
	}
}
