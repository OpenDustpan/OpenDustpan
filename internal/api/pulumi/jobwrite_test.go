package pulumi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// jobPort is the port that answers whether a job may write a stack.
type jobPort interface {
	jobwritestest.Port[stack.ID]
	jobwritestest.EncryptPort[stack.ID]
}

// anyJob is a job port that lets each job write.
type anyJob struct{}

func (anyJob) CheckStateWrite(context.Context, string, stack.ID) error { return nil }

func (anyJob) CheckEncrypt(context.Context, string, stack.ID) error { return nil }

// TestJobWriteAuditsTheRefusalOfTheStackService lets the guard allow each write,
// while the update service has no job port and refuses each job. The start, the
// cancel and the import answer 403 with one denied entry, for a job token and for a
// principal with only one mark of a job token. The job made the update, so the
// handler lets a valid job token pass. So the test fails when the route does not
// name the job to the service.
func TestJobWriteAuditsTheRefusalOfTheStackService(t *testing.T) {
	t.Parallel()

	for mark, authn := range jobMarks() {
		for _, tc := range []struct {
			name, path, body string
			ofUpdate         bool
		}{
			{"start", "", "{}", true},
			{"cancel", "/cancel", "", true},
			{"import", "/import", `{"version":3,"deployment":{"resources":[]}}`, false},
		} {
			t.Run(tc.name+" with "+mark, func(t *testing.T) {
				t.Parallel()

				f := markedFixture(t, authn, nil)

				path := tc.path
				if tc.ofUpdate {
					path = newUpdatePath(t, f, authn.job) + tc.path
				}

				status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod"+path, tc.body))
				if status != http.StatusForbidden || deniedCount(f) != 1 ||
					!strings.Contains(body, identity.JobTokenWriteText) {
					t.Fatalf("answer = %d with %d denied entries, want 403, 1 and the text for a job token: %s",
						status, deniedCount(f), body)
				}
			})
		}
	}
}

// newUpdatePath creates an update of the stack of f from the job job, or from a
// person when job is empty, and returns its path below the stack.
func newUpdatePath(t *testing.T, f updateFixture, job string) string {
	t.Helper()

	u, err := f.updates.Create(stack.WithJob(t.Context(), job), f.ref,
		stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "", GateBasis: ""})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	return "/update/" + u.ID.String()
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
	f.handler.ServeStackTags(rec, req, p, obj)

	if rec.Code != http.StatusForbidden || deniedCount(f) != 1 {
		t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", rec.Code, deniedCount(f), rec.Body)
	}
}

// refusingJobs is a job port that refuses each question.
type refusingJobs struct{}

func (refusingJobs) CheckStateWrite(context.Context, string, stack.ID) error {
	return identity.ErrDenied
}

func (refusingJobs) CheckEncrypt(context.Context, string, stack.ID) error { return identity.ErrDenied }

// TestEncryptAsksAboutTheJob sends the two encrypt requests of a job that the port refuses.
// The authorizer allows everything, so only the check before the encryption refuses. It
// answers 403, sends no ciphertext and writes one denied entry.
func TestEncryptAsksAboutTheJob(t *testing.T) {
	t.Parallel()

	for path, body := range map[string]string{
		"/encrypt": `{"plaintext":"aGk="}`, "/batch-encrypt": `{"plaintexts":["aGk="]}`,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			f := markedFixture(t, jobMarks()["a job token"], refusingJobs{})

			status, answer := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod"+path, body))
			if status != http.StatusForbidden || deniedCount(f) != 1 || strings.Contains(answer, "ciphertext") {
				t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", status, deniedCount(f), answer)
			}
		})
	}
}

// TestJobActsOnlyOnItsOwnUpdate starts and cancels an update as job-a. The state
// guard allows each write and the port lets each job write. Only the job that made
// the update gets an answer other than 403. The second job of the same starter, the
// starter and a principal with one mark of a job token are refused with one denied
// entry, before the guard runs.
func TestJobActsOnlyOnItsOwnUpdate(t *testing.T) {
	t.Parallel()

	marks := jobMarks()

	for _, tc := range []struct {
		name   string
		maker  string
		caller markedAuthenticator
		status int
	}{
		{"its own update", "job-a", marks["a job token"], http.StatusOK},
		{"the update of a second job of the starter", "job-b", marks["a job token"], http.StatusForbidden},
		{"the update of the starter", "", marks["a job token"], http.StatusForbidden},
		{"a job ID with an access token", "job-a", marks["a job ID with an access token"], http.StatusForbidden},
		{"a job token with no job ID", "", marks["a job token with no job ID"], http.StatusForbidden},
		{
			"a job token with no job ID on an update of its kind", "invalid-job-token",
			marks["a job token with no job ID"], http.StatusForbidden,
		},
	} {
		for action, suffix := range map[string]string{"start": "", "cancel": "/cancel"} {
			t.Run(action+" of "+tc.name, func(t *testing.T) {
				t.Parallel()

				checkOwnUpdate(t, tc.maker, tc.caller, suffix, tc.status)
			})
		}
	}
}

// checkOwnUpdate sends the action suffix for an update of the job maker as caller. A
// status of 200 means that the handler lets the action pass to the guard. The cancel
// can still get a conflict then, because the update did not start.
func checkOwnUpdate(t *testing.T, maker string, caller markedAuthenticator, suffix string, want int) {
	t.Helper()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedMarkedFixture(t, caller, guard)
	path := "/api/stacks/acme/web/prod" + newUpdatePath(t, f, maker) + suffix

	status, body := f.doUpdate(t, accessRequest(http.MethodPost, path, "{}"))
	if want == http.StatusOK {
		if status == http.StatusForbidden || len(guard.checks()) != 1 {
			t.Fatalf("answer = %d after %d checks, want no 403 and one check: %s", status, len(guard.checks()), body)
		}

		return
	}

	if status != want || deniedCount(f) != 1 || len(guard.checks()) != 0 {
		t.Fatalf("answer = %d with %d denied entries after %d checks, want %d, 1 and 0: %s",
			status, deniedCount(f), len(guard.checks()), want, body)
	}
}

func guardedMarkedFixture(t *testing.T, authn markedAuthenticator, guard *stateGuard) updateFixture {
	t.Helper()

	return newUpdateFixtureWithAuthenticator(t, allowAll(), authn, fixtureOptions{
		manual: nil, jobs: anyJob{}, checker: nil, limit: 0, cutoff: 0, replayer: nil,
		guard: guard, placer: nil, placement: nil,
	})
}

// TestJobRestoresNoCheckpoint restores a stack version with each mark of a job
// token. The state guard and the port allow each write. The version does not exist,
// so the answer 403 comes from the check of the handler, before the stack service.
func TestJobRestoresNoCheckpoint(t *testing.T) {
	t.Parallel()

	for name, authn := range jobMarks() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard(gate.ResultAllow, nil)
			f := guardedMarkedFixture(t, authn, guard)

			status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/restore/9", ""))
			if status != http.StatusForbidden || deniedCount(f) != 1 || len(guard.checks()) != 0 {
				t.Fatalf("answer = %d with %d denied entries after %d checks, want 403, 1 and 0: %s",
					status, deniedCount(f), len(guard.checks()), body)
			}
		})
	}
}
