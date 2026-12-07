package jobs_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestJobAnswerShowsRefProtected proves that the job answer shows the flag
// that the server fixed at the start, and shows no flag for a job that did not
// start from a protected ref.
func TestJobAnswerShowsRefProtected(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		ref       string
		protected bool
		want      string
	}{
		{"protected ref", "main", true, `"refProtected":true`},
		{"other ref", "feature/x", false, `"refProtected":false`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.Spec.Location.Ref = tt.ref
			j.Spec.RefProtected = tt.protected
			j.Source = job.SourceAPI

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			if rec.Code != http.StatusOK {
				t.Fatalf("job document = %d %s, want 200", rec.Code, rec.Body.String())
			}

			body := rec.Body.String()
			for _, want := range []string{tt.want, `"ref":"` + tt.ref + `"`, `"source":"` + string(job.SourceAPI) + `"`} {
				if !strings.Contains(body, want) {
					t.Errorf("job document %s: want %s", body, want)
				}
			}
		})
	}
}

// TestJobShowsNullRunAs proves that a step with no run-as shows "runAs": null,
// not {"uid": 0, "gid": 0}, and that a step with a run-as shows its user and
// group.
//
// Removal test: return a zero value for a nil run-as, and the row with no
// run-as shows the user 0.
func TestJobShowsNullRunAs(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		runAs *job.RunAs
		want  string
	}{
		{"no run-as", nil, `"runAs":null`},
		{"a run-as", &job.RunAs{UID: 3000, GID: 3001}, `"runAs":{"uid":3000,"gid":3001}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.Phases[0].Steps[0].RunAs = tt.runAs

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("job document = %d %s, want %s", rec.Code, rec.Body.String(), tt.want)
			}
		})
	}
}
