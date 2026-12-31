package runnerapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

type observedClaims struct {
	job.Claimer

	attempt chan struct{}
}

func (c observedClaims) Claim(ctx context.Context, req job.ClaimRequest) (job.Assignment, error) {
	a, err := c.Claimer.Claim(ctx, req)
	select {
	case c.attempt <- struct{}{}:
	default:
	}
	return a, err
}

func TestPollWakesOnSameInstanceStart(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkWaitingPolls(t, b)
		})
	}
}

func checkWaitingPolls(t *testing.T, b backend) {
	t.Helper()

	attempt := make(chan struct{}, 4)
	e := newEnvServing(t, b.open, func(_ stores, o *serveOptions) {
		o.mutate = func(cfg *runnerapi.Config) {
			cfg.PollInterval = time.Minute
			cfg.Claimer = observedClaims{Claimer: cfg.Claimer, attempt: attempt}
		}
	})
	pool := e.createPool()
	done := make(chan *protocol.Work, 2)
	for _, name := range []string{"builder-1", "builder-2"} {
		r := joinedBuilder(t, e, pool, name)
		go func() { done <- r.poll(4 * time.Second) }()
		select {
		case <-attempt:
		case <-pollTimeout(t, 3*time.Second):
			t.Fatal("no immediate claim")
		}
	}
	e.startOperationAt("other", "unrelated", 0)
	select {
	case <-attempt:
		t.Error("unrelated kind woke poll")
	case <-pollTimeout(t, 50*time.Millisecond):
	}
	e.startOperation(pool)
	// The fallback timer of the handler is a minute and each poll waits 4
	// seconds, so only the start signal can give a waiting poll the work.
	// The test waits for the answer of the poll and not for a time: the claim
	// after the wake takes many database round trips, and their time follows
	// the load of the host.
	if w := <-done; w == nil {
		t.Error("the waiting poll ended with no work: the start did not wake it")
	}
	requireBroadcast(t, attempt)
	dispatchPlan(t, e, pool, unitOf(t, e.store, e.fence, "second"))
	if <-done == nil {
		t.Error("second poll missed work")
	}
}

func requireBroadcast(t *testing.T, attempt <-chan struct{}) {
	t.Helper()
	// Both subscribers retry. The runner that loses the claim stays open.
	for range 2 {
		select {
		case <-attempt:
		case <-pollTimeout(t, time.Second):
			t.Fatal("missing claim after broadcast")
		}
	}
}

// A duplicate job ID fails the insert after the dispatch wrote its operation.
func TestDispatchRollbackDoesNotWake(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			checkRollback(t, b)
		})
	}
}

func checkRollback(t *testing.T, b backend) {
	t.Helper()

	e := newEnvOn(t, b.open)
	pool := e.createPool()
	kind := job.RunnerKind(pool)
	source, ok := e.store.operations.(durable.StartSource)
	if !ok {
		t.Fatal("missing start signals")
	}
	wake, stop := source.SubscribeStarts([]durable.Kind{kind})
	defer stop()
	j := dispatchPlan(t, e, pool, unitOf(t, e.store, e.fence, "rollback"))
	requireStart(t, wake)
	j.State = job.StateQueued
	start := durable.StartRequest{Key: "rolled-back", Kind: kind, Version: 1, Input: nil}
	if _, _, err := e.store.jobs.Create(t.Context(), j, &start, e.fence, nil); err == nil {
		t.Fatal("duplicate job accepted")
	}
	select {
	case <-wake:
		t.Fatal("rollback woke a poll")
	default:
	}
	if _, created, err := e.store.operations.Start(t.Context(), start); err != nil || !created {
		t.Fatalf("operation survived rollback: %v", err)
	}
	requireStart(t, wake)
	e.startOperationAt(pool, start.Key, 1)
	select {
	case <-wake:
		t.Fatal("existing operation woke a poll")
	default:
	}
}

func requireStart(t *testing.T, wake <-chan struct{}) {
	t.Helper()
	select {
	case <-wake:
	default:
		t.Fatal("committed start did not wake")
	}
}

type silentStore struct{ durable.Store }

func TestPollRetriesAfterLostSignal(t *testing.T) {
	t.Parallel()
	attempt := make(chan struct{}, 1)
	e := newEnvServing(t, openSQLite, func(_ stores, o *serveOptions) {
		o.mutate = func(cfg *runnerapi.Config) {
			cfg.Operations = silentStore{Store: cfg.Operations}
			cfg.Claimer = observedClaims{Claimer: cfg.Claimer, attempt: attempt}
		}
	})
	pool := e.createPool()
	r := joinedBuilder(t, e, pool, "builder")
	done := make(chan *protocol.Work, 1)
	go func() { done <- r.poll(2 * time.Second) }()
	select {
	case <-attempt:
	case <-pollTimeout(t, time.Second):
		t.Fatal("first claim did not run")
	}
	e.startOperation(pool)
	if <-done == nil {
		t.Fatal("timer missed work")
	}
}

// Bound waits on the real HTTP server and stop the timer when the test ends.
func pollTimeout(t *testing.T, wait time.Duration) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	t.Cleanup(cancel)
	return ctx.Done()
}

// observedPollEnv reports completion of the initial claim so a test can
// change the runner while the poll is open.
func observedPollEnv(t *testing.T, configure func(*runnerapi.Config)) (*env, <-chan struct{}) {
	t.Helper()
	attempt := make(chan struct{}, 1)
	e := newEnvServing(t, openSQLite, func(_ stores, o *serveOptions) {
		o.mutate = func(cfg *runnerapi.Config) {
			cfg.Claimer = observedClaims{Claimer: cfg.Claimer, attempt: attempt}
			if configure != nil {
				configure(cfg)
			}
		}
	})
	return e, attempt
}

func openWaitingPoll(t *testing.T, r *fakeRunner, attempt <-chan struct{}, wait time.Duration) <-chan *protocol.Work {
	t.Helper()
	done := make(chan *protocol.Work, 1)
	go func() { defer close(done); done <- r.poll(wait) }()
	select {
	case <-attempt:
	case <-pollTimeout(t, 3*time.Second):
		t.Fatal("no initial claim")
	}
	return done
}

func TestRetireDuringWait(t *testing.T) {
	t.Parallel()
	e, attempt := observedPollEnv(t, func(cfg *runnerapi.Config) { cfg.PollInterval = time.Minute })
	pool := e.createPool()
	r := joinedBuilder(t, e, pool, "builder")
	done := openWaitingPoll(t, r, attempt, 5*time.Second)
	status, body := e.admin(
		"/api/dustpan/v1/namespaces/acme/runners/"+r.id+"/retire",
		nil,
	)
	if status != http.StatusNoContent {
		t.Fatalf("retire = %d %s", status, body)
	}
	e.startOperation(pool)
	select {
	case w := <-done:
		if w != nil {
			t.Fatal("retired runner claimed work")
		}
	case <-pollTimeout(t, time.Second):
		t.Fatal("retired runner did not end its poll on wake")
	}
	status, body = r.call(
		protocol.PathPoll,
		protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion},
	)
	if status != http.StatusForbidden || errorCode(t, body) != protocol.ErrorRetired {
		t.Fatalf("next poll = %d %s, want 403 retired", status, body)
	}
}

func TestCommitBeforeSubscribe(t *testing.T) {
	t.Parallel()
	e, _ := observedPollEnv(t, func(cfg *runnerapi.Config) { cfg.PollInterval = time.Minute })
	pool := e.createPool()
	r := joinedBuilder(t, e, pool, "builder")
	e.startOperation(pool)
	if w := r.poll(time.Second); w == nil || w.Job != phaseKey {
		t.Fatal("initial claim missed queued work")
	}
}

// TestPollEndsWhenTheServerStops checks that a waiting poll answers 204 at the
// stop signal: an HTTP shutdown waits for the open requests.
//
// Removal test: remove the case of h.stopping from waitForWork.
func TestPollEndsWhenTheServerStops(t *testing.T) {
	t.Parallel()

	stopping := make(chan struct{})
	e, attempt := observedPollEnv(t, func(cfg *runnerapi.Config) {
		cfg.PollInterval = time.Minute
		cfg.Stopping = stopping
	})
	r := joinedBuilder(t, e, e.createPool(), "builder-1")
	done := openWaitingPoll(t, r, attempt, protocol.MaxPollWait)

	close(stopping)

	select {
	case w := <-done:
		if w != nil {
			t.Fatalf("poll = %v, want no work", w)
		}
	case <-pollTimeout(t, 10*time.Second):
		t.Fatal("the poll still waits after the stop signal")
	}
}

// TestPollTakesNoClaimAfterTheStop checks that a server that shuts down gives no
// queued work to a runner: the runner gets it from the next server.
//
// Removal test: remove the check of h.stopping before pollOnce.
func TestPollTakesNoClaimAfterTheStop(t *testing.T) {
	t.Parallel()

	stopping := make(chan struct{})
	e, _ := observedPollEnv(t, func(cfg *runnerapi.Config) { cfg.Stopping = stopping })
	pool := e.createPool()
	r := joinedBuilder(t, e, pool, "builder-1")

	e.startOperation(pool)
	close(stopping)

	if w := r.poll(time.Second); w != nil {
		t.Fatalf("poll after the stop = %v, want no work", w)
	}
}
