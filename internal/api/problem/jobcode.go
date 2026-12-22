package problem

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
)

// JobCode returns the answer to a start of a job that got no commit for its ref
// or no source snapshot, and false for any other error. Each API that starts a
// job uses it, so that they give one answer. The texts come from package job and
// hold no text of the Git host.
func JobCode(err error) (Problem, bool) {
	if missing, ok := errors.AsType[*job.RefNotFoundError](err); ok {
		return RefusedText(missing.Error(), http.StatusUnprocessableEntity, errcode.JobRefNotFound), true
	}

	if !errors.Is(err, job.ErrSourceUnavailable) {
		return Pass()
	}

	p := New(http.StatusServiceUnavailable, errcode.JobSourceUnavailable,
		job.ErrSourceUnavailable.Error()+": start the job again after the Retry-After time")
	p.RetryAfter = StoreRetryAfter

	if host, ok := errors.AsType[*job.SourceUnavailableError](err); ok {
		p.Message = host.Error()
		p.RetryAfter = max(host.After, StoreRetryAfter)
	}

	return p, true
}
