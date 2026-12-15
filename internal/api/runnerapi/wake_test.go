package runnerapi_test

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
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
	select {
	case w := <-done:
		if w == nil {
			t.Error("empty poll")
		}
	case <-pollTimeout(t, time.Second):
		t.Error("no work within one second")
		<-done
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
	source, ok := e.store.operations.(interface {
		SubscribeStarts(kinds []durable.Kind) (<-chan struct{}, func())
	})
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
