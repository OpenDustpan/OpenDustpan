package codec

import (
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/stack"
)

// JobClaimRow is the claim of a job on the operation of its current phase, as
// one read of the two rows gives it. An operation that no runner holds has an
// empty Owner and the ExpiresAtMs 0.
type JobClaimRow struct {
	JobState       string
	Operation      string
	OperationState string
	Owner          string
	Token          int64
	ExpiresAtMs    int64
	// Fence is the failover version of the namespace of the job.
	Fence int64
}

// Live returns the claim, and true when it lives at the time nowMs of the
// clock of the database: the state of the job allows a live job token, the
// operation runs, an owner holds it with a claim token, and the claim ends
// after nowMs. Every other row, also one with an unknown state, is not live.
func (r JobClaimRow) Live(nowMs int64) (stack.JobClaim, bool) {
	live := jobtoken.JobStateLive(job.State(r.JobState)) &&
		r.OperationState == string(durable.StateRunning) &&
		r.Operation != "" && r.Owner != "" && r.Token > 0 && r.ExpiresAtMs > nowMs
	if !live {
		return stack.JobClaim{Operation: "", Token: 0, Fence: 0}, false
	}

	return stack.JobClaim{Operation: r.Operation, Token: r.Token, Fence: r.Fence}, true
}
