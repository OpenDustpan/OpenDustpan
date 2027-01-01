package runnerapi_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

func joinedBuilder(t *testing.T, e *env, pool, name string) *fakeRunner {
	t.Helper()
	r := e.newRunner(name)
	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s", status, body)
	}
	return r
}

func requireLimited(t *testing.T, e *env, status int, body []byte) {
	t.Helper()
	if status != http.StatusTooManyRequests || errorCode(t, body) != protocol.ErrorRateLimited ||
		e.last.Load().Get("Retry-After") != "1" {
		t.Fatalf("got %d %s, want 429 rate-limited with Retry-After 1", status, body)
	}
}

func TestEleventhPollGets429(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkPollLimit(t, b)
		})
	}
}

func checkPollLimit(t *testing.T, b backend) {
	t.Helper()

	now := fresh(t).at.Truncate(time.Second)
	e := newEnvServing(t, b.open, func(_ stores, o *serveOptions) { o.now = func() time.Time { return now } })
	pool := e.createPool()
	r := joinedBuilder(t, e, pool, "builder-1")
	other := joinedBuilder(t, e, pool, "builder-2")
	req := protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion}
	for range 12 {
		if status, _ := r.callWith(other.priv, protocol.PathPoll, req); status != http.StatusUnauthorized {
			t.Fatalf("bad proof = %d", status)
		}
	}
	poll := func(st stamp) int {
		status, _ := r.rawSigned(r.priv, protocol.PathPoll, req, r.release, st)
		return status
	}
	first := fresh(t)
	if poll(first) != http.StatusNoContent || poll(first) != http.StatusUnauthorized {
		t.Fatal("expected one poll and one replay refusal")
	}
	for range 9 {
		r.poll(0)
	}
	if poll(first) != http.StatusUnauthorized {
		t.Fatal("rate limit hid replay")
	}
	limited := fresh(t)
	status, body := r.rawSigned(r.priv, protocol.PathPoll, req, r.release, limited)
	requireLimited(t, e, status, body)
	other.poll(0)
	now = now.Add(time.Second)
	if poll(limited) != http.StatusNoContent {
		t.Fatal("limited poll used its nonce")
	}
	for range 9 {
		r.poll(0)
	}
}

func TestFiftyFirstSessionRequestGets429(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			now := fresh(t).at
			log := newTestAudit()
			s := newSessionEnvWith(
				t,
				b,
				func(cfg *runnerapi.Config) { cfg.Audit = log; cfg.Now = func() time.Time { return now } },
			)
			l := s.launch()
			bad := l.post(protocol.PathSessionRenew, nil)
			bad.key = s.runner.priv
			if status, _ := l.do(bad); status != http.StatusUnauthorized {
				t.Fatalf("bad session proof = %d", status)
			}
			for range 50 {
				renewOf(t, l)
			}
			status, body := l.do(l.post(protocol.PathSessionRenew, nil))
			requireLimited(t, s.env, status, body)
			requireRateAudit(t, log, sessionRefusedAction, s.runner.id)
			status, body = l.do(l.upload(logPath(0), []byte("chunk")))
			requireLimited(t, s.env, status, body)
			s.startOperationAt(s.pool, "another/0", job.PhaseVersion)
			s.work = s.runner.poll(time.Second)
			if s.work == nil {
				t.Fatal("no second claim")
			}
			renewOf(t, s.launch())
			now = now.Add(time.Second)
			renewOf(t, l)
		})
	}
}

func TestLimiterRefusalCreatesNoPoll(t *testing.T) {
	t.Parallel()
	now := fresh(t).at
	var seconds atomic.Int64
	log := newTestAudit()
	e, attempt := observedPollEnv(t, func(cfg *runnerapi.Config) {
		cfg.Now = func() time.Time { return now.Add(time.Duration(seconds.Load()) * time.Second) }
		cfg.PollInterval = time.Minute
		cfg.Audit = log
	})
	pool := e.createPool()
	r := joinedBuilder(t, e, pool, "builder")
	for range 9 {
		r.poll(0)
		select {
		case <-attempt:
		default:
			t.Fatal("poll skipped initial claim")
		}
	}
	done := openWaitingPoll(t, r, attempt, 5*time.Second)
	req := protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion}
	status, body := r.call(protocol.PathPoll, req)
	requireLimited(t, e, status, body)
	requireRateAudit(t, log, "runner.poll.refused", r.id)
	seconds.Add(1)
	status, body = r.call(protocol.PathPoll, req)
	if status != http.StatusTooManyRequests || e.last.Load().Get("Retry-After") != "5" {
		t.Fatalf("first poll lost its slot: %d %s", status, body)
	}
	e.startOperation(pool)
	if w := <-done; w == nil || w.Job != phaseKey {
		t.Fatal("original poll lost work")
	}
	if w := r.poll(0); w != nil {
		t.Fatal("work claimed twice")
	}
}

func requireRateAudit(t *testing.T, log *testAudit, action, subject string) {
	t.Helper()
	entries := deniedEntries(t, log, action)
	for i := range entries {
		entry := &entries[i]
		if entry.Subject == subject && strings.HasPrefix(entry.Reason, protocol.ErrorRateLimited+" on ") {
			return
		}
	}
	t.Fatalf("no rate refusal for %s and %s", action, subject)
}

// A store with only UseNonce cannot inspect a replay without consuming a
// new nonce. At capacity refuse both. After reset the store still rejects
// the replay and accepts the proof it did not see.
func TestPollLimitWithUseNonceOnly(t *testing.T) {
	t.Parallel()
	now := fresh(t).at
	e, _ := observedPollEnv(t, func(cfg *runnerapi.Config) {
		cfg.Handoffs = useNonceOnly{SessionStore: cfg.Handoffs}
		cfg.Now = func() time.Time { return now }
	})
	r := joinedBuilder(t, e, e.createPool(), "builder")
	poll := func(st stamp, want int) {
		t.Helper()
		status, body := r.rawSigned(
			r.priv,
			protocol.PathPoll,
			protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion},
			r.release,
			st,
		)
		if status != want {
			t.Fatalf("poll = %d %s, want %d", status, body, want)
		}
	}
	used, unused := fresh(t), fresh(t)
	poll(used, http.StatusNoContent)
	for range 9 {
		r.poll(0)
	}
	poll(used, http.StatusTooManyRequests)
	poll(unused, http.StatusTooManyRequests)
	now = now.Add(time.Second)
	poll(used, http.StatusUnauthorized)
	poll(unused, http.StatusNoContent)
}

// useNonceOnly hides the conditional nonce of the wrapped store. It keeps the
// handoff token check, which every session store of the handler needs.
type useNonceOnly struct {
	runner.SessionStore
}

// CheckHandoffToken passes the check to the wrapped store.
func (w useNonceOnly) CheckHandoffToken(ctx context.Context, sum string, kind runner.SessionKind, now time.Time) error {
	return forwardHandoffCheck(ctx, w.SessionStore, sum, kind, now)
}
