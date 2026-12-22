package jobs_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// tokenLimitBody is the limit of the job token in the answer of a job read.
type tokenLimitBody struct {
	Actions      []identity.Action `json:"actions"`
	StartupReads []string          `json:"startupReads"`
}

// TestGetJobShowsTheTokenLimit reads a job in each phase. The answer has the list
// of actions that the rule of job tokens applies in that phase and the start-up
// reads. A job that ended and a job without a runner have no job token, so the
// answer has no limit.
func TestGetJobShowsTheTokenLimit(t *testing.T) {
	t.Parallel()

	limit := func(actions []identity.Action) *tokenLimitBody {
		return &tokenLimitBody{Actions: actions, StartupReads: []string{"entitlement-set", "user", "default-organization"}}
	}

	for _, tc := range []struct {
		name   string
		change func(j *job.Job)
		want   *tokenLimitBody
	}{
		{"the plan phase", func(j *job.Job) { j.Current = 0 }, limit(identity.JobTokenPlanActions())},
		{"the apply phase", func(j *job.Job) { j.Current = 1 }, limit(identity.JobTokenApplyActions())},
		{"a job that ended", func(j *job.Job) { j.State = job.StateCanceled }, nil},
		{"a write-back job", func(j *job.Job) { j.Spec.Executor = job.ExecutorWriteBack }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stored := runningJob(t, testJob)
			tc.change(&stored)

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			var got struct {
				TokenLimit *tokenLimitBody `json:"tokenLimit"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("answer = %d %s, %v; want 200 with a job", rec.Code, rec.Body, err)
			}

			if !reflect.DeepEqual(got.TokenLimit, tc.want) {
				t.Fatalf("tokenLimit = %+v, want %+v", got.TokenLimit, tc.want)
			}
		})
	}
}
