package jobtoken

import "time"

// StepDeadline returns the end of the step timeout plus the grace period,
// counted from stepStart. stepStart is the start of the step, which is the
// time of the credentials request: the launcher asks for the token just
// before it runs the step. A token record keeps this deadline as its hard
// expiry. Each credentials request computes its own deadline from its own
// time, so a new request for the same step gets a new deadline.
func StepDeadline(stepStart time.Time, stepTimeout, grace time.Duration) time.Time {
	return stepStart.Add(stepTimeout + grace)
}

// Expiry returns the expiry of the job token of one step at its issue: the
// earlier of the end of the claim and the step deadline. The caller refuses an
// issue whose expiry is not after its clock, so a past time here ends in a
// refusal and no token.
func Expiry(claimEnd, stepDeadline time.Time) time.Time {
	return earlier(claimEnd, stepDeadline)
}

func earlier(claimEnd, stepEnd time.Time) time.Time {
	if claimEnd.Before(stepEnd) {
		return claimEnd
	}

	return stepEnd
}
