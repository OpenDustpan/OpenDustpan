package tfe_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// jobCreateWorkspaces records the job that each Create gets in its context.
type jobCreateWorkspaces struct {
	stubWorkspaces

	mu   *sync.Mutex
	jobs *[]string
}

// Create keeps the job of ctx, then creates the workspace as the stub does.
func (w jobCreateWorkspaces) Create(
	ctx context.Context,
	ref workspace.Ref,
	p workspace.Placement,
) (workspace.Workspace, error) {
	w.mu.Lock()
	*w.jobs = append(*w.jobs, workspace.JobFrom(ctx))
	w.mu.Unlock()

	return w.stubWorkspaces.Create(ctx, ref, p)
}

// jobIDOnAccessToken authenticates the test token as an access token whose
// principal names a job. That is no job token, so it passes no job.
type jobIDOnAccessToken struct{}

func (jobIDOnAccessToken) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, raw)
	if err != nil {
		return identity.Principal{}, err
	}

	p.JobID = "job-1"

	return p, nil
}

// TestCreateWorkspaceRefusesAJob proves that the TFE create of a workspace refuses
// each principal with a mark of a job token before the service, although the
// authorizer allows it. An access token of a person creates the workspace.
func TestCreateWorkspaceRefusesAJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		auth   identity.Authenticator
		status int
		calls  int
	}{
		{name: "job token", auth: jobTokenAuthenticator{}, status: http.StatusForbidden, calls: 0},
		{name: "access token that names a job", auth: jobIDOnAccessToken{}, status: http.StatusForbidden, calls: 0},
		{name: "access token", auth: tokenAuthenticator{}, status: http.StatusCreated, calls: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var jobs []string

			authz := selectiveAuthorizer{deny: map[identity.Action]bool{}}
			workspaces := jobCreateWorkspaces{stubWorkspaces: stubWorkspaces{}, mu: &sync.Mutex{}, jobs: &jobs}

			handler, err := tfe.NewHandler(tfe.Config{
				Registry:       nil,
				Authenticator:  tt.auth,
				Authorizer:     authz,
				AddressGate:    nil,
				Logger:         slog.New(slog.DiscardHandler),
				Namespaces:     newTestNamespaces(t),
				Workspaces:     workspaces,
				OutputChecker:  newTestOutputChecker(t, authz, workspaces),
				BaseURL:        baseurl.Resolver{},
				Audit:          newTestAudit(),
				Gate:           nil,
				MaxStateBytes:  0,
				OnAuditFailure: nil,
				DenialLimiter:  nil,
				Sessions:       nil,
				SessionPolicy:  nil,
				StateGuard:     stategate.Off("the test keeps no gates"),
				Placer:         testPlacer(),
				Pools:          nil,
			})
			if err != nil {
				t.Fatalf("handler: %v", err)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, workspaceRequest(t, http.MethodPost, "/api/v2/organizations/acme/workspaces",
				createBody("fresh")))

			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.status, rec.Body.String())
			}

			if len(jobs) != tt.calls || slices.ContainsFunc(jobs, func(id string) bool { return id != "" }) {
				t.Fatalf("jobs of the creates = %q, want %d creates with no job", jobs, tt.calls)
			}
		})
	}
}
