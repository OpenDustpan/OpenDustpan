package problem

import (
	"errors"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
)

// JobCode returns the answer to a start of a job whose source filter the server
// cannot read, that got no commit for its ref or no source snapshot, or that is over
// the limit of the starts with no job, and false for any other error. Each API that starts a
// job uses it, so that they give one answer. The texts come from package job and
// hold no text of the Git host.
func JobCode(err error) (Problem, bool) {
	if missing, ok := errors.AsType[*job.RefNotFoundError](err); ok {
		return RefusedText(missing.Error(), http.StatusUnprocessableEntity, errcode.JobRefNotFound), true
	}

	if errors.Is(err, job.ErrSourceFilterUnavailable) {
		// The text is fixed: the port error can hold driver text.
		return RefusedText(sourceFilterText(err), http.StatusServiceUnavailable,
			errcode.JobSourceFilterUnavailable), true
	}

	if limited, ok := errors.AsType[*job.SourceLimitError](err); ok {
		p := RefusedText(limited.Error()+": start the job again after the Retry-After time",
			http.StatusTooManyRequests, errcode.JobSourceLimit)
		p.RetryAfter = max(limited.After, time.Second)

		return p, true
	}

	if !errors.Is(err, job.ErrSourceUnavailable) {
		return Pass()
	}

	p := New(http.StatusServiceUnavailable, errcode.JobSourceUnavailable,
		job.ErrSourceUnavailable.Error()+": start the job again after the Retry-After time")
	p.RetryAfter = StoreRetryAfter

	if host, ok := errors.AsType[*job.SourceUnavailableError](err); ok {
		p.Message = host.Error()
		p.RetryAfter = min(max(host.After, StoreRetryAfter), maxHostWait)
	}

	return p, true
}

// maxHostWait is the longest wait that an answer gives for a Git host. A Git host
// can ask for an hour, and a client must come back sooner.
const maxHostWait = time.Minute

// sourceFilterText returns the text of a start whose source filter the service
// could not read. It names the namespace and never the port error.
func sourceFilterText(err error) string {
	if e, ok := errors.AsType[*job.SourceFilterError](err); ok {
		return e.Text()
	}

	return "Source filter is not available. Retry the start."
}
