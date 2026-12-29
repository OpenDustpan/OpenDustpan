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

	const record = "gdr-abcdefghijklmnopqrst"

	for _, tc := range []struct {
		record gate.RecordID
		result gate.Result
		want   string
	}{
		{record, gate.ResultWarn, `"decision":{"record":"` + record + `","result":"warn","at":"1970-01-01T00:00:01Z"}`},
		{
			record, gate.ResultError,
			`"at":"1970-01-01T00:00:01Z","nextEvaluationAt":"1970-01-01T00:10:01Z"}`,
		},
		// A restored row can hold any text. The answer never shows it.
		{"<script>", gate.ResultWarn, ""},
		{record, "<script>", ""},
	} {
		var d job.PlanDecision

		d.Record, d.Result, d.At, d.Plan.Plan = tc.record, tc.result, time.Unix(1, 0).UTC(), "pln-1"
		stored.Phases[0].Decision = &d
		handler = newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored))

		rec := serve(t, handler, get)
		body := rec.Body.String()

		if rec.Code != http.StatusOK || !strings.Contains(body, tc.want) ||
			strings.Contains(body, `"decision"`) != (tc.want != "") {
			t.Fatalf("%s %s: answer = %d %s, want %q", tc.record, tc.result, rec.Code, body, tc.want)
		}
	}
}
