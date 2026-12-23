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
// cancel, the import and the restore answer 403 with one denied entry, for a job
// token and for a principal with only one mark of a job token. The cancel, the
// import and the restore have no check of the marks in the handler. So the test
// fails when the route does not name the job to the service.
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
			{"restore", "/restore/1", "", false},
		} {
			t.Run(tc.name+" with "+mark, func(t *testing.T) {
				t.Parallel()

				f := markedFixture(t, authn, nil)
				seedRestoreVersion(t, f)

				path := tc.path
				if tc.ofUpdate {
					path = newUpdatePath(t, f) + tc.path
				}

				status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod"+path, tc.body))
				if status != http.StatusForbidden || deniedCount(f) != 1 {
					t.Fatalf("answer = %d with %d denied entries, want 403 and 1: %s", status, deniedCount(f), body)
				}
			})
		}
	}
}

// newUpdatePath creates an update of the stack of f and returns its path below the
// stack.
func newUpdatePath(t *testing.T, f updateFixture) string {
	t.Helper()

	u, err := f.updates.Create(t.Context(), f.ref,
		stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: ""})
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
