package maintenance

import "context"

// ActiveJob is a job whose executor runs a phase that changes resources, state
// or the code in git.
type ActiveJob struct {
	// ID is the job ID.
	ID string
	// Unit is the reference of the unit of the job, for example
	// "opentofu:acme/network". It is empty for a job row that the store
	// cannot decode.
	Unit string
	// Phase is the kind of the phase that runs, for example "apply". It is
	// empty when the server cannot tell the phase.
	Phase string
}

// reference names the job in the answer of an enter, for example
// "job job-abc of opentofu:acme/network (phase apply)".
func (j ActiveJob) reference() string {
	out := "job " + j.ID

	if j.Unit != "" {
		out += " of " + j.Unit
	}

	if j.Phase == "" {
		return out + " (phase unknown)"
	}

	return out + " (phase " + j.Phase + ")"
}

// jobsHelp is the end of the ErrActiveWork text that names a job: the ways
// out, and what force can cost.
const jobsHelp = "wait until each job ends, or cancel it and wait for its end. " +
	"With force, the server goes on while the jobs run, and a job can then lose its result and its state"

// Jobs lists the jobs that maintenance mode must not interrupt. The
// conformance cases of the port are in package job/jobtest.
type Jobs interface {
	// ActiveJobs returns each job of the installation that is running or
	// canceling in a phase that changes resources, state or the code in git,
	// in no fixed order. A job stays in the result until the store has the end
	// of the phase, also when its runner stopped renewing. A job in a plan
	// phase, and a job that no executor has claimed, are not in the result. A
	// job row in one of these states that the store cannot decode is in the
	// result, because the store cannot tell its phase. It changes nothing.
	ActiveJobs(ctx context.Context) ([]ActiveJob, error)
}
