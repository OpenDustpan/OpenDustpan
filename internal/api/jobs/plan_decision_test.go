package jobs_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestGetJobShowsThePlanDecision proves that a phase names the decision record of
// its plan, the result and the time, and that a phase with none has no field.
func TestGetJobShowsThePlanDecision(t *testing.T) {
	t.Parallel()

	stored := runningJob(t, testJob)
	handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored))
	get := request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken}

	if rec := serve(t, handler, get); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"decision"`) {
		t.Fatalf("answer = %d %s, want no decision", rec.Code, rec.Body.String())
	}

	var d job.PlanDecision

	d.Record, d.Result, d.At = "gdr-1", gate.ResultWarn, time.Unix(1, 0).UTC()
	stored.Phases[0].Decision = &d
	handler = newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored))

	const want = `"decision":{"record":"gdr-1","result":"warn","at":"1970-01-01T00:00:01Z"}`

	if rec := serve(t, handler, get); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("answer = %d %s, want %s", rec.Code, rec.Body.String(), want)
	}
}
