package runnerapi_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestPollClaimsWithStoredLabels shows that a poll claims with the labels of
// the stored runner: the runner joined with zone=a, so it gets the operation
// that requires zone=a and never the one that requires zone=b. A poll request
// has no labels, so the runner cannot give itself a label.
func TestPollClaimsWithStoredLabels(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	e.startLabelled(pool, "job-b/0", map[string]string{"zone": "b"})

	if work := r.poll(100 * time.Millisecond); work != nil {
		t.Fatalf("poll with the operation that requires zone=b = %+v, want 204", work)
	}

	e.startLabelled(pool, "job-a/0", map[string]string{"zone": "a"})

	work := r.poll(2 * time.Second)
	if work == nil || work.Job != "job-a/0" {
		t.Fatalf("poll with the operation that requires zone=a = %+v, want the work of job-a/0", work)
	}
}

// TestPollRefusesClaimWithMissingLabels sends a claim that does not match the
// labels directly to the handler, as if the claim query of the store failed:
// the claimer gives a phase whose job requires gpu=yes to a runner with
// zone=a only. The handler gives the claim back and the runner gets no work.
func TestPollRefusesClaimWithMissingLabels(t *testing.T) {
	t.Parallel()

	var base *opsClaimer

	e := newEnvWith(t, openSQLite, func(s stores) job.Claimer {
		base = &opsClaimer{ops: s.operations, released: atomic.Int64{}, mu: sync.Mutex{}, reasons: nil}

		return &labelledClaimer{opsClaimer: base, required: map[string]string{"gpu": "yes"}}
	})
	pool := e.createPool()
	r := e.newRunner("builder-1")

	if status, body := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	e.startOperation(pool)

	if work := r.poll(100 * time.Millisecond); work != nil {
		t.Fatalf("poll with a claim of a job that requires gpu=yes = %+v, want 204", work)
	}

	if base == nil {
		t.Fatal("the claimer was not made")
	}

	if base.released.Load() == 0 {
		t.Fatal("the handler did not give back the claim of a job whose labels the runner does not hold")
	}
}

// startLabelled starts the durable operation key of the phases of the pool
// with the required labels.
func (e *env) startLabelled(pool, key string, labels map[string]string) {
	e.t.Helper()

	req := durable.StartRequest{Key: key, Kind: job.RunnerKind(pool), Version: 0, Input: nil}.WithLabels(labels)
	if _, _, err := e.store.operations.Start(e.t.Context(), req); err != nil {
		e.t.Fatalf("start operation %s: %v", key, err)
	}
}

// labelledClaimer claims as opsClaimer does, ignores the labels of the
// request, and gives each assignment a job that requires required.
type labelledClaimer struct {
	*opsClaimer

	required map[string]string
}

func (c *labelledClaimer) Claim(ctx context.Context, req job.ClaimRequest) (job.Assignment, error) {
	req.Labels = nil

	a, err := c.opsClaimer.Claim(ctx, req)
	if err != nil {
		return job.Assignment{}, err
	}

	a.Job.Spec, err = a.Job.Spec.WithRequiredLabels(c.required)
	if err != nil {
		return job.Assignment{}, fmt.Errorf("required labels: %w", err)
	}

	return a, nil
}
