package jobs_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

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

// TestJobShowsNoResultOfAnOpenStep proves that a step with no end shows
// "exitCode": null, also when its phase ended, and that a step that ended shows its
// code.
//
// Removal test: return the stored code for each step, and the first two rows show
// the code 0 of a success.
func TestJobShowsNoResultOfAnOpenStep(t *testing.T) {
	t.Parallel()

	ended := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	for _, tt := range []struct {
		name     string
		finished time.Time
		exit     int
		phaseEnd time.Time
		want     string
	}{
		{"a step that runs", time.Time{}, 0, time.Time{}, `"exitCode":null`},
		{"a step with no end in a phase that ended", time.Time{}, 0, ended, `"exitCode":null`},
		{"a success", ended, 0, ended, `"exitCode":0`},
		{"a failure", ended, 2, ended, `"exitCode":2`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			phase := &j.Phases[0]
			phase.FinishedAt = tt.phaseEnd
			phase.Steps[0].FinishedAt, phase.Steps[0].ExitCode = tt.finished, tt.exit

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("job document = %d %s, want %s", rec.Code, rec.Body.String(), tt.want)
			}
		})
	}
}

// TestJobAnswerShowsTheExecution checks that the job answer names where the steps and the
// time limits came from, each on its own, and that a write-back job shows none.
func TestJobAnswerShowsTheExecution(t *testing.T) {
	t.Parallel()

	digest := "sha256:" + strings.Repeat("0a", 32)

	fromProfile, err := job.NewExecution(job.DefaultOrigin(),
		map[job.PhaseKind]time.Duration{job.PhasePlan: 90 * time.Minute}, job.ProfileOrigin("prf-1", 4, digest))
	if err != nil {
		t.Fatal(err)
	}

	var none job.Execution

	for name, tt := range map[string]struct {
		executor  job.ExecutorKind
		execution job.Execution
		want      string
	}{
		"defaults": {
			job.ExecutorRunner, none,
			`"execution":{"stepsOrigin":{"source":"default"},"timeouts":{},"timeoutsOrigin":{"source":"default"}}`,
		},
		"profile": {
			job.ExecutorRunner, fromProfile,
			`"execution":{"stepsOrigin":{"source":"default"},"timeouts":{"plan":"1h30m0s"},` +
				`"timeoutsOrigin":{"source":"profile","profileId":"prf-1","revision":4,"digest":"` + digest + `"}}`,
		},
		"write-back": {job.ExecutorWriteBack, none, ""},
	} {
		j := runningJob(t, testJob)
		j.Spec.Executor = tt.executor
		j.Spec = j.Spec.WithExecution(tt.execution)

		handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
		body := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken}).
			Body.String()

		if tt.want == "" && strings.Contains(body, `"execution"`) || !strings.Contains(body, tt.want) {
			t.Errorf("%s: job document %s, want %q", name, body, tt.want)
		}
	}
}
