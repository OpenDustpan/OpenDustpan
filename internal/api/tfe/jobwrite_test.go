package tfe_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// refusingDeclare is a workspace port that refuses each declare because the
// job may not write state.
type refusingDeclare struct {
	lockedByWorkspaces
}

func (refusingDeclare) BeginStateInCollection(
	context.Context, workspace.ID, string, workspace.NewState, workspace.Authority,
) (workspace.PendingState, error) {
	var none workspace.PendingState

	return none, fmt.Errorf("new state: %w", workspace.ErrJobWrite)
}

// declareAsJob declares a state version with the job token of job-a.
func declareAsJob(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()

	req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
	req.Header.Set("Authorization", "Bearer token-job-a")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// TestJobDeclareUnderItsLockMeetsTheGuard declares state with a job token
// under the lock that the job holds. The workspace port accepts each declare,
// so the handler is the only check. It fails when the handler stops asking the
// guard.
func TestJobDeclareUnderItsLockMeetsTheGuard(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		err     error
		status  int
		written int
	}{
		{"the job model refuses", fmt.Errorf("%w: plan phase", identity.ErrDenied), http.StatusForbidden, 0},
		{"the job model allows", nil, http.StatusCreated, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "", jobID: "job-a"}
			guard, entries := newFakeGuard(nil), newTestAudit()
			guard.jobErr = tc.err

			rec := declareAsJob(t, newTwoTokenHandlerWithAudit(t, ws, guard, entries))
			if rec.Code != tc.status || ws.count() != tc.written {
				t.Fatalf("declare answers %d with %d writes, want %d and %d: %s",
					rec.Code, ws.count(), tc.status, tc.written, rec.Body)
			}

			if len(guard.jobSeen) != 1 || guard.jobSeen[0].Principal.JobID != "job-a" || guard.jobSeen[0].PlanLock {
				t.Fatalf("guard checks = %+v, want one of job-a that is no plan lock", guard.jobSeen)
			}

			if tc.err != nil {
				checkDenied(t, entries, identity.ActionUnitWrite)
			}
		})
	}
}

// TestJobDeclareAuditsTheRefusalOfTheService makes the workspace service
// refuse the job while the guard allows it. The declare answers 403 and writes
// one denied unit:write entry.
func TestJobDeclareAuditsTheRefusalOfTheService(t *testing.T) {
	t.Parallel()

	held := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "", jobID: "job-a"}
	ws := refusingDeclare{held}
	entries := newTestAudit()

	rec := declareAsJob(t, newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), entries))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("declare answers %d, want 403: %s", rec.Code, rec.Body)
	}

	checkDenied(t, entries, identity.ActionUnitWrite)
}

// refuseForceUnlock makes w refuse each force-unlock, because the job may not write
// state. job gets the job that the context names.
func refuseForceUnlock(w lockedByWorkspaces, job *string) {
	w.onForce = func(ctx context.Context) error {
		*job = workspace.JobFrom(ctx)

		return fmt.Errorf("force-unlock: %w", workspace.ErrJobWrite)
	}
}

// TestJobForceUnlockAuditsTheRefusalOfTheService makes the workspace service
// refuse the force-unlock of a job while the authorizer and the guard allow it.
// The call names the job to the service, answers 403 and writes one denied
// unit:write-forced entry.
func TestJobForceUnlockAuditsTheRefusalOfTheService(t *testing.T) {
	t.Parallel()

	var job string

	held := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "", jobID: "job-b"}
	entries := newTestAudit()
	refuseForceUnlock(held, &job)

	h := newTwoTokenHandlerWithAudit(t, held, newFakeGuard(nil), entries)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v2/workspaces/ws-test123/actions/force-unlock", http.NoBody)
	req.Header.Set("Authorization", "Bearer token-job-a")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden || job != "job-a" {
		t.Fatalf("force-unlock answers %d for the job %q, want 403 for job-a: %s", rec.Code, job, rec.Body)
	}

	checkDenied(t, entries, identity.ActionUnitWriteForced)
}

// jobSeen is a workspace port that records the job that the context of a declare,
// an unlock or a force-unlock names, and refuses the call.
type jobSeen struct {
	lockedByWorkspaces

	job *string
}

func (s jobSeen) BeginStateInCollection(
	ctx context.Context, _ workspace.ID, _ string, _ workspace.NewState, _ workspace.Authority,
) (workspace.PendingState, error) {
	*s.job = workspace.JobFrom(ctx)

	var none workspace.PendingState

	return none, fmt.Errorf("new state: %w", workspace.ErrJobWrite)
}

func (s jobSeen) Unlock(ctx context.Context, _ workspace.ID, _ string) (workspace.Workspace, error) {
	*s.job = workspace.JobFrom(ctx)

	var none workspace.Workspace

	return none, fmt.Errorf("unlock: %w", workspace.ErrJobWrite)
}

func (s jobSeen) LockForJobInCollection(
	_ context.Context, _ workspace.ID, _, _, jobID string,
) (workspace.Workspace, error) {
	*s.job = jobID

	var none workspace.Workspace

	return none, fmt.Errorf("lock: %w", workspace.ErrJobWrite)
}

// TestServiceSeesEachJobMark locks, declares state, unlocks and force-unlocks as a
// principal with only one mark of a job token, while the authorizer and the guard
// allow it. The service gets a job that no job has, so it does not take the caller
// for a person. The declare runs in a free workspace, because the handler refuses a
// job under the lock of a person.
func TestServiceSeesEachJobMark(t *testing.T) {
	t.Parallel()

	const actions = "/api/v2/workspaces/ws-test123/actions/"

	for _, caller := range []string{"token-only-job-id", "token-only-job-credential"} {
		for name, newRequest := range map[string]func(t *testing.T) *http.Request{
			"declare": func(t *testing.T) *http.Request {
				t.Helper()

				return createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			},
			"lock": func(t *testing.T) *http.Request {
				t.Helper()

				return httptest.NewRequestWithContext(t.Context(), http.MethodPost, actions+"lock", http.NoBody)
			},
			"unlock": func(t *testing.T) *http.Request {
				t.Helper()

				return httptest.NewRequestWithContext(t.Context(), http.MethodPost, actions+"unlock", http.NoBody)
			},
			"force-unlock": func(t *testing.T) *http.Request {
				t.Helper()

				return httptest.NewRequestWithContext(t.Context(), http.MethodPost, actions+"force-unlock", http.NoBody)
			},
		} {
			t.Run(caller+"/"+name, func(t *testing.T) {
				t.Parallel()

				checkServiceSeesJobMark(t, caller, name, newRequest(t))
			})
		}
	}
}

// checkServiceSeesJobMark sends req as caller and checks that the service got the ID
// that no job has.
func checkServiceSeesJobMark(t *testing.T, caller, name string, req *http.Request) {
	t.Helper()

	var job string

	// A lock request reaches the service only for a free workspace.
	holder := "tester"
	if name == "lock" {
		holder = ""
	}

	held := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: holder, tokenID: "", jobID: ""}
	if name == "declare" {
		held.holder = ""
	}

	refuseForceUnlock(held, &job)

	port := jobSeen{lockedByWorkspaces: held, job: &job}
	h := newTwoTokenHandlerWithAudit(t, port, newFakeGuard(nil), newTestAudit())

	req.Header.Set("Authorization", "Bearer "+caller)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden || job != "invalid-job-token" {
		t.Fatalf("answer = %d for the job %q, want 403 for the invalid mark: %s", rec.Code, job, rec.Body)
	}
}
