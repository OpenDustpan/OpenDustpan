package problem_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/pkg/job"
)

// errCodeDetail stands for a text that no answer may hold.
var errCodeDetail = errors.New("detail-of-the-host")

// TestJobCode proves the answer to a start that got no code: its status, its code,
// its wait, and that it holds only the text of package job.
func TestJobCode(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		err    error
		code   string
		status int
		wait   time.Duration
	}{
		{
			"no ref", &job.RefNotFoundError{Repository: "acme/infra", Ref: "gone"}, "job.ref-not-found",
			http.StatusUnprocessableEntity, 0,
		},
		{
			"no answer", &job.SourceUnavailableError{After: 0}, "job.source-unavailable",
			http.StatusServiceUnavailable, problem.StoreRetryAfter,
		},
		{
			"a wait of the Git host", &job.SourceUnavailableError{After: time.Minute}, "job.source-unavailable",
			http.StatusServiceUnavailable, time.Minute,
		},
		{
			"a long wait of the Git host", &job.SourceUnavailableError{After: time.Hour}, "job.source-unavailable",
			http.StatusServiceUnavailable, time.Minute,
		},
		{
			"lost snapshots", job.ErrSourceUnavailable, "job.source-unavailable", http.StatusServiceUnavailable,
			problem.StoreRetryAfter,
		},
		{
			"an unreadable filter", &job.SourceFilterError{Namespace: "acme", Err: errCodeDetail},
			"job.source-filter-unavailable", http.StatusServiceUnavailable, 0,
		},
		{
			"a filter error with no namespace", job.ErrSourceFilterUnavailable, "job.source-filter-unavailable",
			http.StatusServiceUnavailable, 0,
		},
		{
			"too many starts with no job", &job.SourceLimitError{After: 40 * time.Second}, "job.source-limit",
			http.StatusTooManyRequests, 40 * time.Second,
		},
	} {
		p, ok := problem.JobCode(fmt.Errorf("start: %w: %w", tt.err, errCodeDetail))
		if !ok || p.Code != tt.code || p.Status != tt.status || p.RetryAfter != tt.wait ||
			strings.Contains(p.Message, errCodeDetail.Error()) {
			t.Errorf("%s: JobCode = %+v, %v", tt.name, p, ok)
		}
	}

	if p, ok := problem.JobCode(errCodeDetail); ok {
		t.Errorf("JobCode of another error = %+v, want no answer", p)
	}
}
