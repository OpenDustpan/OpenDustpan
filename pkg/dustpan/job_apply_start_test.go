package dustpan_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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

// TestApplyStartStoresTwoPhases starts an apply and a destroy of a workspace
// through the HTTP handler, with the server's grant checks and planner. The
// stored job plans first, and no step of the plan phase changes resources.
func TestApplyStartStoresTwoPhases(t *testing.T) {
	t.Parallel()

	for _, op := range []job.Operation{job.OperationApply, job.OperationDestroy} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			fx := dustpan.NewApplyStartFixture(t, "admin")
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/dustpan/v1/namespaces/acme/jobs", strings.NewReader(`{"unit":{"tool":"opentofu","name":"net"},`+
					`"operation":"`+string(op)+`","location":{"repository":"acme/infra","ref":"main"}}`))
			req.Header.Set("Authorization", "token "+fx.Token)
			req.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			fx.Handler.ServeHTTP(rec, req)

			var doc struct {
				ID job.ID `json:"id"`
			}

			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusCreated {
				t.Fatalf("start = %d %s, want 201", rec.Code, rec.Body.String())
			}

			j, err := fx.Store.Get(t.Context(), doc.ID)
			if err != nil {
				t.Fatalf("read the job: %v", err)
			}

			checkTwoPhases(t, &j, op)
		})
	}
}

// checkTwoPhases checks that j waits at the plan phase of a plan phase and an
// apply phase, and that only steps of the apply phase change resources.
func checkTwoPhases(t *testing.T, j *job.Job, op job.Operation) {
	t.Helper()

	kinds := make([]job.PhaseKind, 0, len(j.Phases))
	for i := range j.Phases {
		kinds = append(kinds, j.Phases[i].Kind)
	}

	if j.Spec.Operation != op || j.Current != 0 ||
		!slices.Equal(kinds, []job.PhaseKind{job.PhasePlan, job.PhaseApply}) {
		t.Fatalf("job = %+v, want the operation %s at the plan phase of two phases", j, op)
	}

	for i := range j.Spec.Steps {
		if s := &j.Spec.Steps[i]; s.ChangesResources && s.Phase != job.PhaseApply {
			t.Errorf("the step %s of the phase %s changes resources", s.Name, s.Phase)
		}
	}
}
