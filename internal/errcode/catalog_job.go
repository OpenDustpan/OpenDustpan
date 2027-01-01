package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// JobAgentDenied means that the rules of the agent refuse the job.
	JobAgentDenied = "job.agent-denied"
	// JobAlreadyApproved means that the caller approved this phase already.
	JobAlreadyApproved = "job.already-approved"
	// JobConflict means that the job changed since the caller read it.
	JobConflict = "job.conflict"
	// JobDamaged means that the stored job cannot be read, and only a cancel
	// can clear it.
	JobDamaged = "job.damaged"
	// JobFinished means that the job ended already.
	JobFinished = "job.finished"
	// JobFrozen means that a freeze stops the job.
	JobFrozen = "job.frozen"
	// JobGateEnforced means that an enforced gate refuses the job.
	JobGateEnforced = "job.gate-enforced"
	// JobBaseCommitGone means that the Git host does not have the base commit of
	// a write-back.
	JobBaseCommitGone = "job.base-commit-gone"
	// JobGitHostRefused means that the Git host refused the code location of a
	// write-back.
	JobGitHostRefused = "job.git-host-refused"
	// JobTooManyEdits means that the starts of write-back jobs, or the reads of
	// their values, used the budget of their Git host connection.
	JobTooManyEdits = "job.too-many-edits"
	// JobGitHostUnavailable means that the Git host did not answer at the start
	// of a write-back.
	JobGitHostUnavailable = "job.git-host-unavailable"
	// JobCheckUnavailable means that the server could not read the unit at the
	// start of a job, so it refuses the start. A second try can pass.
	JobCheckUnavailable = "job.check-unavailable"
	// JobInvalid means that the request to start the job is not valid.
	JobInvalid = "job.invalid"
	// JobNoRequirement means that no requirement of the phase holds the approver.
	JobNoRequirement = "job.no-requirement"
	// JobNoResourceClaim means that the server cannot check the claim on the
	// resources of the job when a runner takes the apply phase.
	JobNoResourceClaim = "job.no-resource-claim"
	// JobNoSource means that the server cannot give the code of the job to a
	// runner.
	JobNoSource = "job.no-source"
	// JobNotAwaitingApproval means that the job waits for no approval.
	JobNotAwaitingApproval = "job.not-awaiting-approval"
	// JobNotFound means that the job does not exist, or that the caller cannot
	// read it.
	JobNotFound = "job.not-found"
	// JobLimit means that the job is over a limit of the job service.
	JobLimit = "job.limit"
	// JobPlanChanged means that the plan of the approval is not the stored plan.
	JobPlanChanged = "job.plan-changed"
	// JobPlanStale means that the stored plan is too old, or was redacted.
	JobPlanStale = "job.plan-stale"
	// JobPolicyDenied means that the policy refuses the job.
	JobPolicyDenied = "job.policy-denied"
	// JobRefNotFound means that the connection to the Git host does not find the
	// ref of the code location.
	JobRefNotFound = "job.ref-not-found"
	// JobSecretsWithheld means that an attached profile covers the unit, and the
	// code of the job is not a protected branch of the repository of the unit.
	JobSecretsWithheld = "job.secrets-withheld"
	// JobSelfApproval means that the person who started the job cannot approve it.
	JobSelfApproval = "job.self-approval"
	// JobSourceFilterUnavailable means that the source filter of the namespace
	// cannot be read, so the server refuses the start.
	JobSourceFilterUnavailable = "job.source-filter-unavailable"
	// JobSourceLimit means that too many starts of the caller or of the namespace
	// asked the Git host and made no job. The header Retry-After has the wait.
	JobSourceLimit = "job.source-limit"
	// JobSourceUnavailable means that the server could not get the commit of the
	// ref or record the fetch of the code. A later start can pass.
	JobSourceUnavailable = "job.source-unavailable"
	// JobUnsupported means that the server cannot run this kind of job.
	JobUnsupported = "job.unsupported"
	// JobPersonNeeded means that only a person can make the request.
	JobPersonNeeded = "job.person-needed"
	// JobWrongState means that the state of the job does not allow the request.
	JobWrongState = "job.wrong-state"
)

// jobSpecs are the codes of a request to start a job that the job
// service refuses. No code of the area has arguments.
func jobSpecs() []Spec {
	meanings := [][2]string{
		{JobAgentDenied, "the rules of the agent refuse the job"},
		{JobAlreadyApproved, "the caller approved this phase already"},
		{JobCheckUnavailable, "the server cannot read the unit at the start of the job, so it refuses the start"},
		{JobConflict, "the job changed since the caller read it"},
		{JobDamaged, "the stored job cannot be read, and only a cancel can clear it"},
		{JobFinished, "the job ended already"},
		{JobFrozen, "a freeze stops the job"},
		{JobGateEnforced, "an enforced gate refuses the job"},
		{JobBaseCommitGone, "the Git host does not have the base commit of a write-back"},
		{JobGitHostRefused, "the Git host refused the code location of a write-back"},
		{JobTooManyEdits, "the namespace started or read too many edits with one Git host connection"},
		{JobGitHostUnavailable, "the Git host did not answer at the start of a write-back"},
		{JobInvalid, "the request to start the job is not valid"},
		{JobLimit, "the job is over a limit of the job service"},
		{JobNotFound, "the job does not exist in the namespace, or the caller cannot read it"},
		{JobNoRequirement, "no requirement of the phase holds the approver"},
		{JobNoResourceClaim, "the server cannot check the claim on the resources of the job"},
		{JobNoSource, "the server cannot give the code of the job to a runner"},
		{JobNotAwaitingApproval, "the job waits for no approval"},
		{JobPlanChanged, "the plan of the approval is not the stored plan"},
		{JobPlanStale, "the stored plan is too old, or was redacted"},
		{JobPolicyDenied, "the policy refuses the job"},
		{JobRefNotFound, "the connection to the Git host does not find the ref of the code location"},
		{
			JobSecretsWithheld,
			"a profile covers the unit, and the code is not a protected branch of the repository of the unit",
		},
		{JobSelfApproval, "the person who started the job cannot approve it"},
		{
			JobSourceFilterUnavailable,
			"the source filter of the namespace cannot be read, so the server refuses the start",
		},
		{JobSourceLimit, "too many starts asked the Git host and made no job"},
		{JobSourceUnavailable, "the server could not get the commit of the ref or start the fetch of the code"},
		{JobUnsupported, "the server cannot run this kind of job"},
		{JobPersonNeeded, "only a person can make the request"},
		{JobWrongState, "the state of the job does not allow the request"},
	}

	out := make([]Spec, 0, len(meanings))
	for _, m := range meanings {
		out = append(out, Spec{Code: m[0], Meaning: m[1], Args: nil})
	}

	return out
}
