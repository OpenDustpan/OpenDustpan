package runnerapi_test

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// reasonCanceled is the reason of each entry of a request that a cancel refuses.
const reasonCanceled = "canceled"

// cancelWork records a cancel of the operation of the claim.
func (s *sessionEnv) cancelWork() {
	s.t.Helper()

	if err := s.store.operations.Cancel(s.t.Context(), durable.ID(s.work.Operation)); err != nil {
		s.t.Fatalf("cancel: %v", err)
	}
}

// cancelingJobs is a job store that answers each job as canceling.
type cancelingJobs struct {
	runnerapi.JobReader
}

// Get implements runnerapi.JobReader.
func (c cancelingJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := c.JobReader.Get(ctx, id)
	j.State = job.StateCanceling

	return j, err
}

// TestCanceledJobGetsNoCredentials proves that a canceled job gets no job token, for
// the cancel of the operation and for the state of the job, each one alone.
func TestCanceledJobGetsNoCredentials(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(cfg *runnerapi.Config)
		cancel bool
	}{
		{"a cancel of the operation", func(*runnerapi.Config) {}, true},
		{"a canceling job", func(cfg *runnerapi.Config) { cfg.Jobs = cancelingJobs{cfg.Jobs} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newTokenEnv(t, 0, 0, tc.change)
			s.launch()

			if tc.cancel {
				s.cancelWork()
			}

			status, body := s.ask("plan")
			if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorCanceled {
				t.Fatalf("credentials after a cancel = %d %s, want 409 canceled", status, body)
			}

			if len(issuedEntries(t, s)) != 0 {
				t.Fatal("the canceled job got a token")
			}

			got := refusedEntries(t, s)
			if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || got[0].Reason != reasonCanceled ||
				got[0].JobID != string(s.job.ID) {
				t.Fatalf("refused entries = %+v, want one denied entry with the reason canceled", got)
			}
		})
	}
}

// TestCanceledJobGetsNoProxy proves that each path of the job proxy refuses a
// canceled job, with one denied entry and with no part of the proxy settings.
func TestCanceledJobGetsNoProxy(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// run cancels the job and then sends the request.
		run func(p *proxyEnv) (int, []byte)
	}{
		{"handoff", func(p *proxyEnv) (int, []byte) {
			p.cancelWork()

			return p.runner.call(opPath(p.work.Operation, "proxy-handoff"), nil)
		}},
		{"session", func(p *proxyEnv) (int, []byte) {
			x := p.newExchange(p.proxyHandoff())
			p.cancelWork()

			return p.proxyExchange(x)
		}},
		{"credential", func(p *proxyEnv) (int, []byte) {
			proxy, _ := p.openProxy()
			p.cancelWork()

			return proxy.do(proxy.post(protocol.PathProxyUpstreamCredential, nil))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newProxyEnv(t)

			status, body := tc.run(p)
			if status != http.StatusConflict || codeOf(t, body) != protocol.ErrorCanceled {
				t.Fatalf("answer = %d %s, want 409 canceled", status, body)
			}

			denied := slices.DeleteFunc(p.auditEntries(), func(e audit.Entry) bool {
				return e.Outcome != audit.OutcomeDenied
			})
			if len(denied) != 1 {
				t.Fatalf("denied entries = %+v, want one", denied)
			}

			if denied[0].Reason != reasonCanceled && !holdsChange(denied[0], "reason", reasonCanceled) {
				t.Errorf("entry = %+v, want the reason canceled", denied[0])
			}
		})
	}
}

// TestCanceledJobStartsNoStep proves that a session starts no step after the cancel,
// and that it still ends the step that runs.
func TestCanceledJobStartsNoStep(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()
			l.expect(t, "step begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), http.StatusNoContent, "")

			s.cancelWork()

			l.expect(t, "a new step", l.post(stepPath(protocol.PathSessionStepBegin, "plan"), nil),
				http.StatusConflict, protocol.ErrorCanceled)
			l.expect(t, "the end of the running step",
				l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
					ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
					CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
					HelperDenials: nil,
				}), http.StatusNoContent, "")
		})
	}
}

// cancelFlag answers each job as canceling after its first Store of true.
type cancelFlag struct{ atomic.Bool }

// Canceling implements identity.JobCancels.
func (c *cancelFlag) Canceling(context.Context, string) (bool, error) { return c.Load(), nil }

// deniedClaims returns the denied entries of action.
func deniedClaims(log *testAudit, action identity.Action) []audit.Entry {
	log.mu.Lock()
	defer log.mu.Unlock()

	return slices.DeleteFunc(slices.Clone(log.entries), func(e audit.Entry) bool {
		return e.Outcome != audit.OutcomeDenied || e.Action != string(action)
	})
}

// TestCanceledJobRegistersNoClaim proves that the token of a canceled job registers no
// claim and lists none, also with an authorizer that allows everything.
func TestCanceledJobRegistersNoClaim(t *testing.T) {
	t.Parallel()

	var canceled cancelFlag

	log := newTestAudit()
	w := newClaimWorldAudited(t, identity.CancelingJobRule{Next: allowAllAuthorizer{}, Jobs: &canceled}, log)
	w.registerClaim(t, "job-1", "null_resource.a")

	before := w.claimCount(t)

	canceled.Store(true)

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
		registerBody(w, "job-1", "null_resource.b"))
	if status != http.StatusNotFound {
		t.Errorf("register after the cancel = %d %s, want 404", status, raw)
	}

	if status, raw = w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil); status != http.StatusNotFound {
		t.Errorf("list after the cancel = %d %s, want 404", status, raw)
	}

	for _, action := range []identity.Action{identity.ActionUnitClaimRegister, identity.ActionUnitRead} {
		if got := deniedClaims(log, action); len(got) != 1 || got[0].Namespace != "acme" || got[0].JobID != "job-1" {
			t.Errorf("denied entries of %s = %+v, want one of job-1 in acme", action, got)
		}
	}

	canceled.Store(false)

	if after := w.claimCount(t); after != before {
		t.Errorf("claims = %d, want %d", after, before)
	}
}

// TestCanceledJobStillOpensItsLauncherSession proves that the launcher of a canceled
// job can still open its session, so that it reports the end of the phase.
func TestCanceledJobStillOpensItsLauncherSession(t *testing.T) {
	t.Parallel()

	s := newTokenEnv(t, 0, 0)
	s.cancelWork()
	s.launch()

	status, body := s.ask("plan")
	if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorCanceled {
		t.Fatalf("credentials after a cancel = %d %s, want 409 canceled", status, body)
	}
}
