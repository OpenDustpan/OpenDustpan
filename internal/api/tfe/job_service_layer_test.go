package tfe_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// callerOf returns the principal that the test token raw names.
func callerOf(t *testing.T, raw string) identity.Principal {
	t.Helper()

	p, err := twoTokenAuthenticator{}.AuthenticateToken(t.Context(), raw)
	if err != nil {
		t.Fatalf("caller of %s: %v", raw, err)
	}

	return p
}

// layerObject returns the unit of the test workspace.
func layerObject(t *testing.T) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", "acme", "prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return obj
}

// TestForceUnlockNamesTheJobToTheService runs a force-unlock as if the route allowed
// the job. The service still gets the job, or an ID that no job has for a principal
// with one mark of a job token. Its refusal answers 403 and writes one denied entry.
func TestForceUnlockNamesTheJobToTheService(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"token-job-a", "token-only-job-id", "token-only-job-credential"} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			var job string

			held := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "", jobID: "job-b"}
			entries, p := newTestAudit(), callerOf(t, caller)
			refuseForceUnlock(held, &job)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)
			req.SetPathValue("id", "ws-test123")

			rec := httptest.NewRecorder()
			tfe.ForceUnlockAsAllowed(
				newTwoTokenHandlerWithAudit(t, held, newFakeGuard(nil), entries), rec, req, p, layerObject(t),
			)

			if rec.Code != http.StatusForbidden || job == "" || job != p.JobMark() {
				t.Fatalf("answer %d with the job %q, want 403 and %q: %s", rec.Code, job, p.JobMark(), rec.Body)
			}

			checkDenied(t, entries, identity.ActionUnitWriteForced)
		})
	}
}

// TestCreateNamesTheJobToTheService runs a create as if the route allowed the job.
// The service still gets each mark of a job token, so it can refuse.
func TestCreateNamesTheJobToTheService(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"token-job-a", "token-only-job-id", "token-only-job-credential", "token-a"} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			var jobs []string

			ws := jobCreateWorkspaces{stubWorkspaces: stubWorkspaces{}, mu: &sync.Mutex{}, jobs: &jobs}
			p := callerOf(t, caller)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

			var placement workspace.Placement

			rec := httptest.NewRecorder()
			tfe.CreateAsAllowed(
				newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), newTestAudit()), rec, req, p, layerObject(t),
				workspace.Ref{Namespace: "acme", Name: "fresh"}, placement,
			)

			if rec.Code != http.StatusCreated || len(jobs) != 1 || jobs[0] != p.JobMark() {
				t.Fatalf("answer %d with the jobs %q, want 201 and %q: %s", rec.Code, jobs, p.JobMark(), rec.Body)
			}
		})
	}
}
