package errcode

// The codes of the read of a stored plan. Each one means that the plan cannot
// be shown, and never that it changes nothing.
const (
	// JobPlanNotAvailable means that the job has no stored plan to read.
	JobPlanNotAvailable = "job.plan-not-available"
	// JobPlanRedacted means that the content of the stored plan is deleted.
	JobPlanRedacted = "job.plan-redacted"
	// JobPlanTooLarge means that the stored plan is above a limit of the read.
	JobPlanTooLarge = "job.plan-too-large"
	// JobPlanUnreadable means that the stored plan is not one that the server
	// can read.
	JobPlanUnreadable = "job.plan-unreadable"
)

// jobPlanSpecs are the codes of the read of a stored plan.
func jobPlanSpecs() []Spec {
	return []Spec{
		{Code: JobPlanNotAvailable, Meaning: "the job has no stored plan to read, or not yet", Args: nil},
		{Code: JobPlanRedacted, Meaning: "the stored plan of the job was redacted or has expired", Args: nil},
		{Code: JobPlanTooLarge, Meaning: "the stored plan of the job is too large to show", Args: nil},
		{Code: JobPlanUnreadable, Meaning: "the server cannot read the stored plan of the job", Args: nil},
	}
}
