package pulumi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// jobAuthenticator authenticates each token as the job token of job-a.
type jobAuthenticator struct{}

func (jobAuthenticator) AuthenticateToken(ctx context.Context, _ string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, "test-token")
	p.Credential, p.JobID = identity.CredentialJobToken, "job-a"

	return p, err
}

// jobFixture returns an update fixture whose caller is the job job-a, with
// guard as its state guard and jobs as the job port of the update service.
func jobFixture(t *testing.T, guard *stateGuard, jobs jobPort) updateFixture {
	t.Helper()

	return newUpdateFixtureWithAuthenticator(t, allowAll(), jobAuthenticator{}, fixtureOptions{
		manual: nil, jobs: jobs, checker: nil, limit: 0, cutoff: 0, replayer: nil, guard: guard, placer: nil,
		placement: nil,
	})
}

// jobPort is the port that answers whether a job may write a stack.
type jobPort = jobwritestest.Port[stack.ID]

// anyJob is a job port that lets each job write.
type anyJob struct{}

func (anyJob) CheckStateWrite(context.Context, string, stack.ID) error { return nil }

// updateStatuses are the answers of createAndStart. started is 0 without a
// start.
type updateStatuses struct{ created, started int }

// createAndStart creates an update at path with body and starts it.
func createAndStart(t *testing.T, f updateFixture, path, body string) updateStatuses {
	t.Helper()

	const base = "/api/stacks/acme/web/prod"

	created, answer := f.doUpdate(t, accessRequest(http.MethodPost, base+path, body))
	if created != http.StatusOK {
		return updateStatuses{created: created, started: 0}
	}

	var u struct {
		UpdateID string `json:"updateID"`
	}
	if err := json.Unmarshal([]byte(answer), &u); err != nil {
		t.Fatalf("decode %q: %v", answer, err)
	}

	started, _ := f.doUpdate(t, accessRequest(http.MethodPost, base+"/update/"+u.UpdateID, "{}"))

	return updateStatuses{created: created, started: started}
}

// TestJobUpdateMeetsTheGuard creates and starts updates with a job token. The
// update service lets each job write, so the handler is the only check. An
// update that writes state meets the guard at its create and at its start. A
// preview and a dry run never meet it.
func TestJobUpdateMeetsTheGuard(t *testing.T) {
	t.Parallel()

	refused := fmt.Errorf("%w: plan phase", identity.ErrDenied)

	for _, tc := range []struct {
		name, path, body string
		err              error
		created, started int
		checks, denied   int
	}{
		{"update refused", "/update", "{}", refused, http.StatusForbidden, 0, 1, 1},
		{"refresh refused", "/refresh", "{}", refused, http.StatusForbidden, 0, 1, 1},
		{"destroy refused", "/destroy", "{}", refused, http.StatusForbidden, 0, 1, 1},
		{"update allowed", "/update", "{}", nil, http.StatusOK, http.StatusOK, 2, 0},
		{"preview", "/preview", "{}", refused, http.StatusOK, http.StatusOK, 0, 0},
		{"dry run", "/update", `{"options":{"dryRun":true}}`, refused, http.StatusOK, http.StatusOK, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard(gate.ResultAllow, tc.err)
			f := jobFixture(t, guard, anyJob{})

			got := createAndStart(t, f, tc.path, tc.body)
			if got.created != tc.created || got.started != tc.started {
				t.Fatalf("create = %d and start = %d, want %d and %d", got.created, got.started, tc.created, tc.started)
			}

			if n := len(guard.checks()); n != tc.checks || deniedCount(f) != tc.denied {
				t.Errorf("%d checks and %d denied entries, want %d and %d", n, deniedCount(f), tc.checks, tc.denied)
			}
		})
	}
}

// TestJobStartMeetsTheGuard starts an update that another caller created. The
// create did not meet the guard, so the check of the start stands alone.
func TestJobStartMeetsTheGuard(t *testing.T) {
	t.Parallel()

	guard := newStateGuard("", fmt.Errorf("%w: plan phase", identity.ErrDenied))
	f := jobFixture(t, guard, anyJob{})

	u, err := f.updates.Create(t.Context(), f.ref,
		stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "alice", RestoredFrom: 0, GitHead: ""})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	status, body := f.doUpdate(t, accessRequest(http.MethodPost,
		"/api/stacks/acme/web/prod/update/"+u.ID.String(), "{}"))
	if status != http.StatusForbidden || deniedCount(f) != 1 {
		t.Fatalf("start = %d with %d denied entries, want 403 and 1: %s", status, deniedCount(f), body)
	}

	after, err := f.updates.Get(t.Context(), f.ref, u.ID)
	if err != nil || after.Status != stack.StatusNotStarted {
		t.Fatalf("update = %s, %v, want not started", after.Status, err)
	}
}

// TestJobWriteAuditsTheRefusalOfTheStackService lets the guard allow the job,
// while the update service has no job port and refuses it. The start, the
// cancel, the import and the restore answer 403 with one denied entry. It fails when the
// adapter stops naming the job to the service.
func TestJobWriteAuditsTheRefusalOfTheStackService(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, path, body string }{
		{"start", "", "{}"},
		{"cancel", "/cancel", ""},
		{"import", "/import", `{"version":3,"deployment":{"resources":[]}}`},
		{"restore", "/restore/1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := jobFixture(t, newStateGuard(gate.ResultAllow, nil), nil)
			seedRestoreVersion(t, f)

			path := tc.path
			if path == "" || path == "/cancel" {
				u, err := f.updates.Create(t.Context(), f.ref,
					stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: ""})
				if err != nil {
					t.Fatalf("create: %v", err)
				}

				path = "/update/" + u.ID.String() + tc.path
			}

			status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod"+path, tc.body))
			if status != http.StatusForbidden || deniedCount(f) != 1 {
				t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", status, deniedCount(f), body)
			}
		})
	}
}

// markedAuthenticator resolves each token to a principal with the marks of a job
// token that the test sets.
type markedAuthenticator struct {
	job        string
	credential identity.Credential
}

func (a markedAuthenticator) AuthenticateToken(ctx context.Context, _ string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, "test-token")
	p.JobID, p.Credential = a.job, a.credential

	return p, err
}

// jobMarks are the principals with any mark of a job token.
func jobMarks() map[string]markedAuthenticator {
	return map[string]markedAuthenticator{
		"a job token":                   {job: "job-a", credential: identity.CredentialJobToken},
		"a job ID with an access token": {job: "job-a", credential: identity.CredentialAccessToken},
		"a job token with no job ID":    {job: "", credential: identity.CredentialJobToken},
	}
}

func markedFixture(t *testing.T, authn markedAuthenticator, jobs jobPort) updateFixture {
	t.Helper()

	return newUpdateFixtureWithAuthenticator(t, allowAll(), authn, fixtureOptions{
		manual: nil, jobs: jobs, checker: nil, limit: 0, cutoff: 0, replayer: nil,
		guard: newStateGuard(gate.ResultAllow, nil), placer: nil, placement: nil,
	})
}

// TestJobTokenChangesNoTags changes the tags of a stack with each mark of a job
// token. The state guard and the port of the job allow each write. The body is
// not valid, so the answer 403 comes from the check of the handler, before the
// stack service.
func TestJobTokenChangesNoTags(t *testing.T) {
	t.Parallel()

	for name, authn := range jobMarks() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := markedFixture(t, authn, anyJob{})

			status, body := f.doUpdate(t, accessRequest(http.MethodPatch, "/api/stacks/acme/web/prod/tags", "not JSON"))
			if status != http.StatusForbidden || deniedCount(f) != 1 {
				t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", status, deniedCount(f), body)
			}
		})
	}
}

// TestStackServiceSeesEachJobMark starts an update with each mark of a job token.
// The state guard allows it, and the stack service has no job port. So the answer
// is 403 only when the route tells the service that a job makes the request.
func TestStackServiceSeesEachJobMark(t *testing.T) {
	t.Parallel()

	for name, authn := range jobMarks() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := markedFixture(t, authn, nil)

			got := createAndStart(t, f, "/update", "{}")
			if got.started != http.StatusForbidden && got.created != http.StatusForbidden {
				t.Fatalf("answers = %+v, want 403 from the stack service", got)
			}
		})
	}
}

// TestStackServiceRefusalOfTagsIsAudited calls the handler of the tags with a
// principal that has no mark of a job, while the context names a job. So only the
// stack service refuses, and the refusal still writes one denied entry.
func TestStackServiceRefusalOfTagsIsAudited(t *testing.T) {
	t.Parallel()

	f := newUpdateFixture(t, allowAll())

	p, err := tokenAuthenticator{}.AuthenticateToken(t.Context(), "test-token")
	if err != nil {
		t.Fatalf("principal: %v", err)
	}

	obj, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("object: %v", err)
	}

	req := httptest.NewRequestWithContext(
		stack.WithJob(t.Context(), "job-a"), http.MethodPatch, "/api/stacks/acme/web/prod/tags",
		strings.NewReader(`{"owner":"mallory"}`),
	)
	req.SetPathValue("namespace", "acme")
	req.SetPathValue("project", "web")
	req.SetPathValue("stack", "prod")

	rec := httptest.NewRecorder()
	f.handler.UpdateStackTags(rec, req, p, obj)

	if rec.Code != http.StatusForbidden || deniedCount(f) != 1 {
		t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", rec.Code, deniedCount(f), rec.Body)
	}
}
