package identity

import "strconv"

// JobAttempt names one attempt of one phase of a job: the durable operation of
// the phase and the claim token of the runner that took it. A runner that takes
// the phase over has a higher claim token, so its attempt has another name. The
// empty value names no attempt. Compare two values with ==, after Known.
type JobAttempt string

// NewJobAttempt returns the attempt of the claim token on the operation. An empty
// operation or a token below 1 names no attempt.
func NewJobAttempt(operation string, token int64) JobAttempt {
	if operation == "" || token < 1 {
		return ""
	}

	return JobAttempt(operation + "/" + strconv.FormatInt(token, 10))
}

// Known reports whether a names an attempt.
func (a JobAttempt) Known() bool { return a != "" }

// WithJobAttempt returns p with the attempt of its job token. Only the
// authenticator of the job tokens calls it.
func (p Principal) WithJobAttempt(a JobAttempt) Principal {
	p.attempt = a

	return p
}

// JobAttempt returns the attempt of the job token that authenticated the request,
// or the empty value for every other credential.
func (p Principal) JobAttempt() JobAttempt {
	if p.JobTokenID() == "" {
		return ""
	}

	return p.attempt
}

// WithAttempt returns o with the attempt of its job.
func (o StateOrigin) WithAttempt(a JobAttempt) StateOrigin {
	o.attempt = a

	return o
}

// Attempt returns the attempt of the job that made the write. It is empty for a
// write that no job made.
func (o StateOrigin) Attempt() JobAttempt {
	if o.Job == "" {
		return ""
	}

	return o.attempt
}
