package job_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestUnitHeldErrorHostileHolder proves that the text of a refused take, which is the
// reason of the blocked job, holds no control character and no long text of the
// holder. The holder comes from a claim or a lock of someone else.
func TestUnitHeldErrorHostileHolder(t *testing.T) {
	t.Parallel()

	hostile := "pat\r\nroot \x1b[31m\u202e" + strings.Repeat("a", 500)

	for name, held := range map[string]*job.UnitHeldError{
		"lock":  {Claim: "", Job: "", Holder: hostile},
		"claim": {Claim: "clm-1", Job: "", Holder: hostile},
		"job":   {Claim: "clm-1", Job: job.ID(hostile), Holder: ""},
	} {
		text := held.Error()
		if strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) || len(text) > 150 {
			t.Errorf("%s: text = %q (%d bytes), want printable ASCII and at most 150 bytes", name, text, len(text))
		}

		if !strings.Contains(text, "pat??root") {
			t.Errorf("%s: text = %q, want the holder with each bad character as ?", name, text)
		}
	}
}

// claimRefusalStore is a job.Store with one dispatched job. It refuses the claim of
// the phase with refusal and records the change that follows.
type claimRefusalStore struct {
	job.Store

	j       job.Job
	refusal error
	after   []job.Change
}

// Get implements job.Store.
func (s *claimRefusalStore) Get(context.Context, job.ID) (job.Job, error) { return s.j, nil }

// Apply implements job.Store.
func (s *claimRefusalStore) Apply(
	_ context.Context, c job.Change, _ namespace.Fence, _ []audit.Entry,
) (job.Job, error) {
	if c.Event == job.EventClaim {
		return job.Job{}, s.refusal
	}

	s.after = append(s.after, c)

	return s.j, nil
}

// oneOperation is a durable.Store with one operation of the job, which it gives
// one time.
type oneOperation struct {
	durable.Store

	op    durable.Operation
	given bool
}

// Claim implements durable.Store.
func (o *oneOperation) Claim(context.Context, durable.ClaimRequest) (durable.Operation, error) {
	if o.given {
		return durable.Operation{}, durable.ErrNoWork
	}

	o.given = true

	return o.op, nil
}

// TestRefusedTakeDecidesTheJob proves what a refused take does with the job: a
// plan that is out of date plans again, and an approval of another plan fails the job,
// because no new plan can make that approval right.
func TestRefusedTakeDecidesTheJob(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		err    error
		event  job.Event
		reason string
	}{
		{"stale plan", job.ErrPlanStale, job.EventHold, ""},
		{"approval of another plan", job.ErrPlanChanged, job.EventPhaseFailed, "another plan"},
		{"unit gone", job.ErrUnitGone, job.EventPhaseFailed, "not in the inventory"},
		{"unit held", &job.UnitHeldError{Claim: "clm-1", Job: "", Holder: "pat"}, job.EventBlocked, "clm-1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			unit, held := claimerUnit(t)
			at := claimerClock()

			j := claimerJob(unit, held.ID)
			j.State = job.StateDispatched
			j.Phases[0].Kind, j.Phases[0].Operation = job.PhaseApply, "op-1"

			base := newSkippingOperations()

			var request durable.ClaimRequest

			op, err := base.Claim(t.Context(), request)
			if err != nil {
				t.Fatalf("operation of the test = %v", err)
			}

			op.ID, op.Claim.Operation, op.Key = "op-1", "op-1", job.PhaseKey(j.ID, 0)
			op.Claim.ExpiresAt = at.Add(time.Hour)
			op.Kind = job.RunnerKind(j.Spec.Pool)

			store := &claimRefusalStore{Store: nil, j: j, refusal: tt.err, after: nil}
			claimer := job.NewClaimer(store, &oneOperation{Store: base, op: op, given: false}, oneNamespace{ns: held},
				jobtest.NoGates{}, job.WithClaimerClock(func() time.Time { return at }))

			_, err = claimer.Claim(t.Context(), job.ClaimRequest{
				Owner: "runner-1", Kinds: []durable.Kind{op.Kind}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
			})
			if !errors.Is(err, durable.ErrNoWork) {
				t.Fatalf("Claim = %v, want ErrNoWork", err)
			}

			if len(store.after) != 1 || store.after[0].Event != tt.event ||
				!strings.Contains(store.after[0].Reason, tt.reason) {
				t.Fatalf(
					"changes after the refusal = %+v, want one %s with the reason %q",
					store.after,
					tt.event,
					tt.reason,
				)
			}
		})
	}
}
