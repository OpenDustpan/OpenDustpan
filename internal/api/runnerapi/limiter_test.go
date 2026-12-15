package runnerapi_test

import (
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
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
			s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) { cfg.Now = func() time.Time { return now } })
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
			status, body = l.do(l.upload(logPath(0), []byte("chunk")))
			requireLimited(t, s.env, status, body)
			s.startOperationAt(s.pool, "another/0", 0)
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
