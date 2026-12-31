package jobtest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
)

// errKeyResult reports a store that passed another result than the stored job.
var errKeyResult = errors.New("the store passed no job.Job to the Completion")

// statusStarted is the status of the stored answer of a start.
const statusStarted = 201

// startText is what a start changes in j: the version, the times, the wait and the
// person.
func startText(j *job.Job) string {
	start := job.PlanStart{Decision: "", Subject: "", PrincipalID: "", At: time.Time{}}
	if d := j.Phases[j.Current].Decision; d != nil && d.Start != nil {
		start = *d.Start
	}

	return fmt.Sprintf("%s v%d %d %q %s %s %s %d", j.ID, j.Version, j.UpdatedAt.UnixMilli(), j.Wait,
		start.Decision, start.Subject, start.PrincipalID, start.At.UnixMilli())
}

// startRef is the request of carol with the key.
func startRef(key string) idempotency.Ref {
	return idempotency.Ref{
		Principal: warnStarter, Method: "POST", Path: "/apply-starts", Key: idempotency.Key(key),
	}
}

// keyedStart starts the replay record of ref and returns a context that carries its
// Completion. The answer is startText of the stored job.
func keyedStart(
	t *testing.T, records idempotency.Store, ref idempotency.Ref,
) (context.Context, *idempotency.Completion) {
	t.Helper()

	res, err := records.Begin(t.Context(), ref, []byte("body"), time.Time{})
	if err != nil || res.Outcome != idempotency.Started {
		t.Fatalf("Begin = %d, %v, want Started", res.Outcome, err)
	}

	c := idempotency.NewCompletion(ref, res.Token, func(result any) (idempotency.Answer, error) {
		j, ok := result.(job.Job)
		if !ok {
			return idempotency.Answer{}, errKeyResult
		}

		return idempotency.Answer{Status: statusStarted, Headers: nil, Body: []byte(startText(&j))}, nil
	})

	return idempotency.WithCompletion(t.Context(), c), c
}

// testStartPlanKeepsTheAnswer proves that a start stores its answer with the job as
// the transaction leaves it.
func testStartPlanKeepsTheAnswer(t *testing.T, h Harness) {
	t.Helper()

	if h.KeyRecords == nil {
		t.Skip("the harness has no replay records")
	}

	x := planFixture(t, h)
	start := warned(t, h, &x)
	ref := startRef("one")
	ctx, c := keyedStart(t, h.KeyRecords, ref)

	if err := x.store.StartPlan(ctx, &x.q, start, x.f.fence, x.e); err != nil || !c.Stored() {
		t.Fatalf("StartPlan = %v, stored %v, want a stored answer", err, c.Stored())
	}

	stored := jobOf(t, h, x.q.ID)
	want := startText(&stored)

	res, err := h.KeyRecords.Begin(t.Context(), ref, []byte("body"), time.Time{})
	if err != nil || res.Outcome != idempotency.Replayed || string(res.Answer.Body) != want {
		t.Fatalf("repeat = %d %s, %v, want the stored job %s", res.Outcome, res.Answer.Body, err, want)
	}
}

// testStartPlanKeepsNoAnswer proves that a refused start, and a start whose record
// another request took, store no answer and change no job.
func testStartPlanKeepsNoAnswer(t *testing.T, h Harness) {
	t.Helper()

	if h.KeyRecords == nil {
		t.Skip("the harness has no replay records")
	}

	x := planFixture(t, h)
	start := warned(t, h, &x)

	other := start
	other.Decision = "gdr-zzzzzzzzzzzzzzzzzzzz"
	ref := startRef("refused")
	ctx, c := keyedStart(t, h.KeyRecords, ref)

	if err := x.store.StartPlan(ctx, &x.q, other, x.f.fence, x.e); !errors.Is(err, job.ErrPlanChanged) || c.Stored() {
		t.Fatalf("StartPlan = %v, stored %v, want ErrPlanChanged and no answer", err, c.Stored())
	}

	res, err := h.KeyRecords.Begin(t.Context(), ref, []byte("body"), time.Time{})
	if err != nil || res.Outcome != idempotency.InProgress {
		t.Fatalf("repeat = %d, %v, want the pending record", res.Outcome, err)
	}

	ctx, c = keyedStart(t, h.KeyRecords, startRef("lost"))
	if err := h.KeyRecords.Abandon(t.Context(), c.Ref, c.Token); err != nil {
		t.Fatal(err)
	}

	if err := x.store.StartPlan(ctx, &x.q, start, x.f.fence, x.e); !errors.Is(err, idempotency.ErrLost) {
		t.Fatalf("StartPlan with a lost record = %v, want ErrLost", err)
	}

	if got := jobOf(t, h, x.q.ID); got.Version != x.q.Version || got.Phases[1].Decision.Start != nil {
		t.Fatalf("job = version %d, start %+v, want no change", got.Version, got.Phases[1].Decision.Start)
	}
}
