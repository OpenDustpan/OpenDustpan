package jobattempt_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestOf proves that only the first attempt that the authenticator bound to the
// request, and only for its job, gives an answer.
func TestOf(t *testing.T) {
	t.Parallel()

	first, second := identity.NewJobAttempt("op-1", 1), identity.NewJobAttempt("op-1", 2)

	bound := jobattempt.WithRequest(t.Context())
	jobattempt.Bind(bound, "job-1", first)
	jobattempt.Bind(bound, "job-1", second)
	jobattempt.Bind(bound, "job-2", second)

	unknown := jobattempt.WithRequest(t.Context())
	jobattempt.Bind(unknown, "job-1", identity.StoredJobAttempt(""))

	noPlace := t.Context()
	jobattempt.Bind(noPlace, "job-1", first)

	noJob := jobattempt.WithRequest(t.Context())
	jobattempt.Bind(noJob, "", first)

	of := func(ctx context.Context) func(string) (identity.JobAttempt, error) {
		return func(jobID string) (identity.JobAttempt, error) { return jobattempt.Of(ctx, jobID) }
	}

	for name, tc := range map[string]struct {
		of    func(jobID string) (identity.JobAttempt, error)
		jobID string
		want  bool
	}{
		"the job":                    {of(bound), "job-1", true},
		"the same request, prepared": {of(jobattempt.WithRequest(bound)), "job-1", true},
		"another job":                {of(bound), "job-2", false},
		"no job":                     {of(bound), "", false},
		"no job and a bound attempt": {of(noJob), "", false},
		"no attempt":                 {of(jobattempt.WithRequest(t.Context())), "job-1", false},
		"an attempt with no name":    {of(unknown), "job-1", false},
		"no place for the attempt":   {of(noPlace), "job-1", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := tc.of(tc.jobID)
			if tc.want && (err != nil || got != first) {
				t.Fatalf("Of = %v, %v, want the first attempt", got, err)
			}

			if !tc.want && (!errors.Is(err, jobattempt.ErrNotBound) || got.Known()) {
				t.Fatalf("Of = %v, %v, want ErrNotBound", got, err)
			}
		})
	}
}

// TestContextHidesTheAttempt proves that no print and no JSON of the context shows
// the operation or the claim token.
func TestContextHidesTheAttempt(t *testing.T) {
	t.Parallel()

	ctx := jobattempt.WithRequest(t.Context())
	jobattempt.Bind(ctx, "job-1", identity.NewJobAttempt("op-hidden", 73958126))

	data, err := json.Marshal([]any{ctx})
	if err != nil {
		t.Fatalf("encode the context: %v", err)
	}

	text := string(data) + fmt.Sprintf("%v %+v", ctx, ctx)
	if strings.Contains(text, "op-hidden") || strings.Contains(text, "73958126") {
		t.Fatalf("the context shows the attempt: %s", text)
	}
}
