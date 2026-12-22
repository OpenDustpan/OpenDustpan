package dustpan_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// claimProbe is an authorizer that rechecks the job claim of each output
// read of a job token, as an output reader does.
type claimProbe struct {
	identity.Authorizer

	mu       sync.Mutex
	consumer job.Job
	results  []error
}

func (c *claimProbe) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, object identity.Object,
) error {
	if action == identity.ActionUnitReadOutputs && p.JobID != "" {
		c.mu.Lock()
		c.results = append(c.results, jobclaim.Recheck(ctx, p, &c.consumer))
		c.mu.Unlock()
	}

	return c.Authorizer.Authorize(ctx, p, action, object)
}

// TestServerRechecksJobClaim reads outputs with a job token through a complete
// server. The server authenticates the token before the route runs and gives
// the route the remembered answer, so the claim must be there from the first
// authentication.
func TestServerRechecksJobClaim(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, path string
		consumer   job.ID
		want       error
	}{
		{"inventory", "/api/dustpan/v1/namespaces/acme/units/%/outputs", "job-1", nil},
		{"tfe", "/api/v2/workspaces/%/current-state-version-outputs", "job-1", nil},
		{"inventory with another job", "/api/dustpan/v1/namespaces/acme/units/%/outputs", "job-2", jobclaim.ErrChanged},
		{"tfe with another job", "/api/v2/workspaces/%/current-state-version-outputs", "job-2", jobclaim.ErrChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkServerRecheck(t, tc.path, tc.consumer, tc.want)
		})
	}
}

// checkServerRecheck reads route with the token of job-1, and rechecks the
// claim against a job with the ID consumer. The character % in route is the ID
// of the workspace.
func checkServerRecheck(t *testing.T, route string, consumer job.ID, want error) {
	t.Helper()

	probe := new(claimProbe)
	probe.Authorizer = new(jobTokenStatePermissive)
	e := setupJobGate(t, func(st *sqlite.Store) (time.Time, []dustpan.Option) {
		now, err := st.DatabaseNow(t.Context())
		if err != nil {
			t.Fatalf("database now: %v", err)
		}

		return now.UTC().Truncate(time.Second), []dustpan.Option{dustpan.WithAuthorizer(probe)}
	})

	m := e.jobMatch(t)
	e.jobs.update(t, "job-1", func(j *job.Job) {
		j.StartedBy, j.StartedByID = m.Claim.Starter.Subject, m.Token.StarterID
		j.Spec.Operation = job.OperationPlan
		j.Phases[0].Operation = string(m.Token.ClaimOperation)
		probe.consumer = *j
		probe.consumer.ID = consumer
	})

	path := strings.Replace(route, "%", e.wsID, 1)

	auth := "token " + e.token
	if strings.HasPrefix(path, "/api/v2/") {
		auth = "Bearer " + e.token
	}

	status, body := doWithAuth(t, e.f, authRequest{method: http.MethodGet, path: path, auth: auth, body: ""})
	if status != http.StatusOK {
		t.Errorf("GET %s = %d %s; rechecks %v", path, status, body, probe.results)
	}

	probe.mu.Lock()
	defer probe.mu.Unlock()

	if len(probe.results) == 0 {
		t.Fatal("the route did not ask for the action to read outputs")
	}

	for _, got := range probe.results {
		if !errors.Is(got, want) {
			t.Errorf("Recheck = %v, want %v", got, want)
		}
	}
}
