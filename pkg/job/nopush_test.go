package job_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestEndWithoutPushChecksTheJobItself sends a push that the claim cannot speak for to a claimer
// whose store checks nothing. The claimer must refuse it before it calls the store. The first case
// is a push that the claimer accepts, so its error comes from the store.
//
// Removal test: remove the call of checkNoPush from EndWithoutPush.
func TestEndWithoutPushChecksTheJobItself(t *testing.T) {
	t.Parallel()

	const token = 3

	unit, held := claimerUnit(t)

	for name, tc := range map[string]struct {
		spoil func(j *job.Job)
		want  error
	}{
		"a push of this claim": {func(*job.Job) {}, errUnwritten},
		"another claim began the push": {func(j *job.Job) {
			j.Phases[0].Steps[0].Token--
		}, job.ErrInvalid},
		"the commit step ended": {func(j *job.Job) {
			j.Phases[0].Steps[0].FinishedAt = claimerClock()
		}, job.ErrInvalid},
		"no commit step": {func(j *job.Job) { j.Phases[0].Steps = nil }, job.ErrInvalid},
		"no intent":      {func(j *job.Job) { j.Intent = nil }, job.ErrInvalid},
		"a delivery": {func(j *job.Job) {
			j.Delivery = new(job.DeliveryResult)
		}, job.ErrInvalid},
		"a review request": {func(j *job.Job) {
			j.Spec.Delivery = job.DeliveryReviewRequest
		}, job.ErrInvalid},
		"a runner job": {func(j *job.Job) { j.Spec.Executor = job.ExecutorRunner }, job.ErrInvalid},
		"a plan phase": {func(j *job.Job) { j.Phases[0].Kind = job.PhasePlan }, job.ErrInvalid},
		"a record that exists": {func(j *job.Job) {
			j.NoPush = &job.NoPush{Cause: job.NoPushRefused, Token: token, At: claimerClock()}
		}, job.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := claimerJob(unit, held.ID)
			j.State, j.Spec.Executor, j.Spec.Delivery = job.StateRunning, job.ExecutorWriteBack, job.DeliveryDirectPush
			j.Intent = &job.DeliveryIntent{Branch: "main", Changes: "sha256:aa"}
			j.Phases[0].Kind = job.PhaseDeliver

			var step job.StepRecord

			step.Name, step.Token, step.StartedAt = job.WriteBackStepCommit, token, claimerClock()
			j.Phases[0].Steps = []job.StepRecord{step}
			tc.spoil(&j)

			ops := newHeldOps(1)
			c := job.NewClaimer(&unwrittenJobs{Store: nil, j: j, err: errUnwritten}, ops,
				failingNamespaces{ns: held, err: nil}, noGates{}, job.WithClaimerClock(claimerClock))

			var pc job.PhaseClaim

			pc.Job, pc.Claim = "job-1", durable.Claim{
				Operation: "op-1", Owner: "instance-a", Token: token, ExpiresAt: claimerClock().Add(time.Minute),
			}

			pc.Fence = held.Fence()

			err := c.EndWithoutPush(t.Context(), pc, job.NoPushRefused, "the Git host refused the write")
			if !errors.Is(err, tc.want) {
				t.Fatalf("EndWithoutPush = %v, want %v", err, tc.want)
			}
		})
	}
}
