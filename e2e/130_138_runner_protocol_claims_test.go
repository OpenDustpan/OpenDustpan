//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Names and limits of the runner loop step. The pool holds the job of this
// step only, so the poll of the runner finds no other job.
const (
	loopAgent = "opendustpan-e2e-runner-loop"
	loopUnit  = "runner-loop"
	loopPool  = "runner-loop"
	// loopRelease is the release that the runner of the step sends. The
	// server binary of the suite is a development build, which accepts the
	// releases 0.0.x.
	loopRelease = "0.0.1"
	// loopTick is the period of each ticker of the loop in the step: the
	// renewals, the heartbeats and the waits. The real periods are a third
	// of the lease and runner.HeartbeatEvery.
	loopTick = 500 * time.Millisecond
	// loopLimit is the longest run of the loop in the step.
	loopLimit = 2 * time.Minute
	// loopPollWait is the longest wait of one poll of the loop.
	loopPollWait = 10 * time.Second
)

var errRunnerLoop = errors.New("the runner loop step did not end as expected")

// loopRunner is the runner of the step: its ID, its key and the lease of the
// pool that the join answer gave.
type loopRunner struct {
	id    string
	key   ed25519.PrivateKey
	lease time.Duration
}

// TestRunnerLoopPollsRenewsAndHeartbeats runs the runner loop of
// pkg/runner/client against the server of each store. The runner joins a
// pool, polls the phase of a plan job, renews its claim and sends heartbeats
// with its key. The step ends the work when the server has answered 200 to a
// renewal and to a heartbeat, and Run then returns nil.
func TestRunnerLoopPollsRenewsAndHeartbeats(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			runnerLoopScenario(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

// runnerLoopScenario makes the unit and the pool, joins a runner and
// starts a plan job while the loop waits for work.
func runnerLoopScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	poolID := makeLoopPool(t, env)
	rec := newLoopRecorder(t, env)
	rn := joinLoopRunner(t, env, rec, poolID)
	rec.runnerID = rn.id

	pollCtx, stopPoll := context.WithTimeout(t.Context(), loopLimit)
	defer stopPoll()
	done := make(chan error, 1)
	go func() { done <- runClaimLoop(t, env, rn, rec) }()
	select {
	case <-rec.polling:
	case err := <-done:
		t.Fatalf("runner ended before poll: %v", err)
	case <-pollCtx.Done():
		t.Fatal("no poll")
	}
	// Allow the request to reach the server before dispatch.
	<-time.NewTimer(200 * time.Millisecond).C
	jobID := startLoopJob(t, env)
	// The step waits for the end of the loop and not for a time after the
	// dispatch. The claim of the poll that the start wakes takes many
	// database round trips, so its time follows the load of the host and not
	// the wake. The handler tests of the wake set the fallback timer of the
	// poll above the wait of the poll, so that only the start signal can give
	// the work there. Here, rec.check requires the work of jobID, and
	// loopLimit bounds the loop.
	if err := <-done; err != nil {
		t.Fatalf("Run = %v, want nil after the context ends", err)
	}

	if err := rec.check(jobID); err != nil {
		t.Fatal(err)
	}
}

// runClaimLoop runs the runner loop of rn with the transport rec. The work
// ends when the server has answered 200 to a renewal and to a heartbeat.
func runClaimLoop(t *testing.T, env *e2e.Env, rn loopRunner, rec *loopRecorder) error {
	t.Helper()

	ctx, stop := context.WithTimeout(t.Context(), loopLimit)
	defer stop()

	loop, err := client.New(client.Config{
		Server: env.URL, Transport: rec, RunnerID: rn.id, Key: rn.key, NextKey: nil, Keys: nil, Concurrency: 0,
		Release: loopRelease, Lease: rn.lease, Wait: loopPollWait,
		BeforePoll: nil, Ticker: loopTicker, Now: nil, Random: nil,
		Logger: slog.New(slog.NewTextHandler(loopLogWriter{t: t}, nil)),
	})
	if err != nil {
		return fmt.Errorf("new loop: %w", err)
	}

	return loop.Run(ctx, func(wctx context.Context, w protocol.Work) error {
		t.Logf("handler: runs operation %s of job %s", w.Operation, w.Job)

		select {
		case <-rec.seen:
			t.Log("handler: the work ends")
			stop()
		case <-wctx.Done():
			t.Logf("handler: the work stopped: %v", context.Cause(wctx))
		}

		return nil
	})
}

// joinLoopRunner makes a join token of the pool poolID and joins a runner
// with a new ed25519 key through the transport rec.
func joinLoopRunner(t *testing.T, env *e2e.Env, rec *loopRecorder, poolID string) loopRunner {
	t.Helper()

	token := makeLoopToken(t, env, poolID)
	resp, priv := sendLoopJoin(t, env, rec, poolID, token.Token)
	if resp.Status != http.StatusOK {
		t.Fatalf("join = %d, want 200", resp.Status)
	}

	var joined protocol.JoinResponse
	if err := json.Unmarshal(resp.Body, &joined); err != nil || joined.Runner == "" {
		t.Fatalf("decode the join answer: %v", err)
	}

	return loopRunner{id: joined.Runner, key: priv, lease: joined.Lease.Std()}
}

type loopToken struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func makeLoopToken(t *testing.T, env *e2e.Env, poolID string) loopToken {
	t.Helper()

	var token loopToken
	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: loopAgent, Name: "runner loop: make a join token", Method: http.MethodPost,
		Path:   "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools/" + poolID + "/join-tokens",
		Body:   "",
		Want:   http.StatusCreated,
		Scheme: "token",
		Check: func(body string) error {
			if err := json.Unmarshal([]byte(body), &token); err != nil || token.Token == "" || token.ID == "" {
				return fmt.Errorf("%w: missing join token or ID", errRunnerLoop)
			}

			return nil
		},
	})

	return token
}

func sendLoopJoin(
	t *testing.T,
	env *e2e.Env,
	rec *loopRecorder,
	poolID, token string,
) (*session.Response, ed25519.PrivateKey) {
	t.Helper()

	target := loopJoinTarget{env: env, rec: rec, poolID: poolID}

	return target.send(t, token, "loop-runner")
}

type loopJoinTarget struct {
	env    *e2e.Env
	rec    *loopRecorder
	poolID string
}

func (target loopJoinTarget) send(t *testing.T, token, name string) (*session.Response, ed25519.PrivateKey) {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate the key of the runner: %v", err)
	}

	raw, err := json.Marshal(protocol.JoinRequest{
		Token: token, Pool: target.poolID, Name: name, Kind: string(runner.KindMachine),
		Isolation: string(runner.IsolationGVisor), Labels: nil, PublicKey: pub,
		Proof: ed25519.Sign(priv, runner.JoinChallenge(target.env.URL, target.poolID, name, token)),
	})
	if err != nil {
		t.Fatalf("encode the join request: %v", err)
	}

	// The join proof follows the clock of the server, as the client of the
	// harness does: a slow start of the env must not make the proof too old.
	var now func() time.Time
	if target.env.SharesClock() {
		now = target.env.Clock(t).Now
	}

	joinClient := &session.Client{
		Server:    target.env.URL,
		Transport: target.rec.inner,
		Release:   loopRelease,
		Now:       now,
		StepUser:  nil,
	}

	resp, err := joinClient.Send(t.Context(), &session.Request{
		Method: http.MethodPost, Path: protocol.PathJoin, Body: raw, Header: nil, NewConn: false,
	})
	if err != nil {
		t.Fatalf("send join: %v", err)
	}

	return resp, priv
}

// loopTicker is the Ticker of the loop in the step: each ticker has the
// period loopTick, so that the renewals and the heartbeats come fast.
func loopTicker(time.Duration) (<-chan time.Time, func()) {
	tick := time.NewTicker(loopTick)

	return tick.C, tick.Stop
}

// loopLogWriter writes each record of the logger of the loop to the test log.
type loopLogWriter struct {
	t *testing.T
}

// Write implements io.Writer.
func (w loopLogWriter) Write(p []byte) (int, error) {
	w.t.Log("loop: " + strings.TrimSpace(string(p)))

	return len(p), nil
}

// httpTransport sends the requests of the runner protocol to the server of
// the environment, with an HTTP client that trusts the server.
type httpTransport struct {
	base   string
	client *http.Client
}

// Do implements session.Transport.
func (h httpTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	hr, err := http.NewRequestWithContext(ctx, req.Method, h.base+req.Path, bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("build %s %s: %w", req.Method, req.Path, err)
	}

	for k, v := range req.Header {
		hr.Header.Set(k, v)
	}

	resp, err := h.client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.Path, err)
	}

	// The read is bounded: one byte above the limit of the loop is enough
	// for the loop to refuse the answer.
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxBody+1))
	if err = errors.Join(readErr, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read %s %s: %w", req.Method, req.Path, err)
	}

	return &session.Response{Status: resp.StatusCode, Body: body, RetryAfter: 0}, nil
}

// loopRecorder is the transport of the loop in the step. It sends each
// request to the server of the environment, logs each poll answer with work,
// each renewal and each heartbeat, and closes seen when the server answered
// 200 to a renewal and to a heartbeat.
type loopRecorder struct {
	t        *testing.T
	inner    httpTransport
	runnerID string
	seen     chan struct{}
	polling  chan struct{}

	mu         sync.Mutex
	works      []protocol.Work
	renewals   int
	heartbeats int
	unsigned   []string
	refused    []string
	closed     bool
}

func newLoopRecorder(t *testing.T, env *e2e.Env) *loopRecorder {
	t.Helper()

	return &loopRecorder{
		t: t, inner: httpTransport{base: env.URL, client: env.BrowserClient(t)}, runnerID: "",
		seen: make(chan struct{}), polling: make(chan struct{}, 1),
		mu: sync.Mutex{}, works: nil, renewals: 0, heartbeats: 0, unsigned: nil, refused: nil, closed: false,
	}
}

// Do implements session.Transport.
func (r *loopRecorder) Do(ctx context.Context, req *session.Request) (*client.Answer, error) {
	if req.Path == protocol.PathPoll {
		signalLoop(r.polling)
	}
	resp, err := r.inner.Do(ctx, req)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// The proof of each call names the runner as its subject.
	if !strings.HasPrefix(req.Header[protocol.HeaderProof], "v1 sub="+r.runnerID+" ") {
		r.unsigned = append(r.unsigned, req.Path)
	}

	if resp.Status >= http.StatusBadRequest {
		r.refused = append(r.refused, fmt.Sprintf("%s answered %d %s", req.Path, resp.Status, resp.Body))
		r.t.Logf("server: %s %s answered %d", req.Method, req.Path, resp.Status)
	} else {
		r.record(req, resp)
	}

	return &client.Answer{
		Status: resp.Status, RetryAfter: resp.RetryAfter, Body: io.NopCloser(bytes.NewReader(resp.Body)),
	}, nil
}

func signalLoop(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// record logs and counts one answer with a status below 400. The caller holds
// mu.
func (r *loopRecorder) record(req *session.Request, resp *session.Response) {
	switch {
	case req.Path == protocol.PathPoll && resp.Status == http.StatusOK:
		var w protocol.Work
		if json.Unmarshal(resp.Body, &w) == nil {
			r.works = append(r.works, w)
		}

		r.t.Logf("server: %s %s answered 200 with operation %s of job %s", req.Method, req.Path, w.Operation, w.Job)
	case req.Path == protocol.PathHeartbeat:
		r.heartbeats++
		r.t.Logf("server: %s %s answered %d (heartbeat %d)", req.Method, req.Path, resp.Status, r.heartbeats)
	case strings.HasPrefix(req.Path, protocol.Prefix+"/claims/") && strings.HasSuffix(req.Path, "/renew"):
		r.renewals++
		r.t.Logf("server: %s %s answered %d (renewal %d)", req.Method, req.Path, resp.Status, r.renewals)
	default:
	}

	if r.renewals > 0 && r.heartbeats > 0 && !r.closed {
		r.closed = true
		close(r.seen)
	}
}

// check returns an error unless the loop polled the phase of the job jobID,
// renewed its claim and sent a heartbeat, each call with the key of the
// runner, and the server refused no call.
func (r *loopRecorder) check(jobID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case len(r.works) != 1 || r.works[0].Job != jobID:
		return fmt.Errorf("%w: polled work %+v, want the phase of job %s", errRunnerLoop, r.works, jobID)
	case r.renewals < 1 || r.heartbeats < 1:
		return fmt.Errorf("%w: %d renewals and %d heartbeats, want at least 1 each", errRunnerLoop,
			r.renewals, r.heartbeats)
	case len(r.unsigned) > 0:
		return fmt.Errorf("%w: calls with no proof of the runner: %q", errRunnerLoop, r.unsigned)
	case len(r.refused) > 0:
		return fmt.Errorf("%w: refused calls: %q", errRunnerLoop, r.refused)
	default:
		return nil
	}
}

// makeLoopPool makes the workspace and the pool of the step and returns the
// ID of the pool.
func makeLoopPool(t *testing.T, env *e2e.Env) string {
	t.Helper()

	var poolID string

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: loopAgent, Name: "runner loop: create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + loopUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: loopAgent, Name: "runner loop: create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + loopPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return decodeLoopID(body, &poolID) },
	})

	if poolID == "" {
		t.Fatal("the pool of the runner loop step has no ID")
	}

	return poolID
}

// startLoopJob starts a plan job in the pool of the step and returns its ID.
func startLoopJob(t *testing.T, env *e2e.Env) string {
	t.Helper()

	var jobID string

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: loopAgent, Name: "runner loop: start a plan job", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs",
		Body: fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,`+
			`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"e2e"}`,
			loopUnit, loopPool),
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return decodeLoopID(body, &jobID) },
	})

	if jobID == "" {
		t.Fatal("the job of the runner loop step has no ID")
	}

	return jobID
}

// decodeLoopID puts the id field of the JSON body in id.
func decodeLoopID(body string, id *string) error {
	var doc struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
		return fmt.Errorf("%w: answer %s has no id: %w", errRunnerLoop, body, err)
	}

	*id = doc.ID

	return nil
}

// TestRunnerRequestLimits uses one server clock second for each burst.
func TestRunnerRequestLimits(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			if !env.SharesClock() || env.HAEnabled() {
				t.Skip("requires one instance with a shared clock")
			}
			checkRequestLimits(t, env)
		})
	}
}

func checkRequestLimits(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	r := env.JoinFakeRunner(ctx, t, e2e.Namespace, makeLoopPool(t, env), "builder")
	for range 10 {
		r.Poll(ctx, t, 0)
	}
	resp := r.PollResponse(ctx, t)
	if resp.RetryAfter != time.Second {
		t.Fatalf("Retry-After = %s", resp.RetryAfter)
	}
	checkRateAnswer(t, resp.Status, resp.Body)
	env.Clock(t).Advance(resp.RetryAfter)
	startLoopJob(t, env)
	work := r.Poll(ctx, t, 0)
	if work == nil {
		t.Fatal("no work after retry")
	}
	l := env.OpenSession(ctx, t, r.Handoff(ctx, t, work.Operation))
	for range 50 {
		if status, body := l.Post(ctx, t, protocol.PathSessionRenew, nil); status != http.StatusOK {
			t.Fatalf("renew = %d %s", status, body)
		}
	}
	status, body := l.Post(ctx, t, protocol.PathSessionRenew, nil)
	checkRateAnswer(t, status, body)
	env.Clock(t).Advance(time.Second)
	if status, body = l.Post(ctx, t, protocol.PathSessionRenew, nil); status != http.StatusOK {
		t.Fatalf("retry = %d %s", status, body)
	}
}

func checkRateAnswer(t *testing.T, status int, body []byte) {
	t.Helper()
	var answer protocol.Error
	if status != http.StatusTooManyRequests || json.Unmarshal(body, &answer) != nil ||
		answer.Code != protocol.ErrorRateLimited {
		t.Fatalf("got %d %s, want 429 rate-limited", status, body)
	}
}
