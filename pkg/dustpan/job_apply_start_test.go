package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestApplyStartRefusals exercises the HTTP handler with the server's grant
// checks and planner. Each request has a live unit in an empty job store.
func TestApplyStartRefusals(t *testing.T) {
	t.Parallel()

	const (
		workspace = `"unit":{"tool":"opentofu","name":"net"}`
		stack     = `"unit":{"tool":"pulumi","name":"app/prod"}`
		location  = `"location":{"repository":"acme/infra","ref":"main"}`
	)

	for _, tc := range []struct {
		name    string
		subject string
		body    string
		status  int
		detail  string
	}{
		{
			"control in operation", "admin", `{` + workspace + `,"operation":"apply\n"}`,
			http.StatusBadRequest, "job.invalid",
		},
		// Omit the location so that a planner must receive the permission
		// denial before the server checks the job settings.
		{
			"planner", "alice", `{` + workspace + `,"operation":"apply"}`,
			http.StatusForbidden, "access.denied",
		},
		{
			"Pulumi stack", "admin", `{` + stack + `,"operation":"apply",` + location + `}`,
			http.StatusUnprocessableEntity, "job.unsupported",
		},
		// The text names each missing part, and the code names the first one.
		{
			"apply with no source", "admin", `{` + workspace + `,"operation":"apply",` + location + `}`,
			http.StatusUnprocessableEntity, `yet","code":422,"errorCode":"job.no-source"`,
		},
		{
			"destroy with no source", "admin", `{` + workspace + `,"operation":"destroy",` + location + `}`,
			http.StatusUnprocessableEntity, "cannot give the code of the job to a runner yet",
		},
		{
			"destroy with no resource claim", "admin", `{` + workspace + `,"operation":"destroy",` + location + `}`,
			http.StatusUnprocessableEntity, "cannot check the claim on the resources",
		},
		// No runner runs the Pulumi CLI: a plan of a live stack is refused too,
		// and stores no job.
		{
			"Pulumi stack plan", "admin", `{` + stack + `,"operation":"plan",` + location + `}`,
			http.StatusUnprocessableEntity, "job.unsupported",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := dustpan.NewApplyStartFixture(t, tc.subject)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/dustpan/v1/namespaces/acme/jobs", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "token "+fx.Token)
			req.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			fx.Handler.ServeHTTP(rec, req)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.detail) {
				t.Errorf("start = %d %s, want %d with %q", rec.Code, rec.Body.String(), tc.status, tc.detail)
			}

			var filter job.Filter
			filter.Namespace = "acme"
			page, err := fx.Store.List(t.Context(), filter)
			if err != nil || len(page.Jobs) != 0 || len(page.Damaged) != 0 {
				t.Fatalf(
					"stored jobs = %d, damaged = %d, error = %v, want none",
					len(page.Jobs),
					len(page.Damaged),
					err,
				)
			}
		})
	}
}
