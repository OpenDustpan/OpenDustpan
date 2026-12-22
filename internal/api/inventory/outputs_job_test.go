package inventory_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// jobAuthenticator verifies "job-token" as the job token of job-1, started by
// alice.
type jobAuthenticator struct{}

func (jobAuthenticator) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	if token != "job-token" {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return identity.Principal{
		Subject: "alice", DisplayName: "alice", Admin: false, TokenID: "jt-1",
		TokenExpiresAt: jobOutputsNow().Add(time.Hour), TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialJobToken, JobID: "job-1",
	}, nil
}

// jobOutputsNow is the fixed clock of the job fixture: the checker reads the
// expiry of the job token against it.
func jobOutputsNow() time.Time {
	return time.UnixMilli(1_790_000_000_000)
}

// runningJob is the live job job-1 of alice for one unit.
type runningJob struct {
	job.Store

	unit identity.Object
}

func (j runningJob) Get(_ context.Context, id job.ID) (job.Job, error) {
	if id != "job-1" {
		return job.Job{}, job.ErrNotFound
	}

	var out job.Job
	out.ID, out.StartedBy, out.State, out.Spec.Unit = "job-1", "alice", job.StateRunning, j.unit

	return out, nil
}

// noRules is a rule store with no rule.
type noRules struct {
	outputshare.Store
}

func (noRules) Find(_ context.Context, _, _ outputshare.Placement) ([]outputshare.Rule, error) {
	return nil, outputshare.ErrNotFound
}

// newJobOutputsFixture returns the outputs fixture for a job of the unit
// stk-9 in jobNamespace.
func newJobOutputsFixture(t *testing.T, jobNamespace namespace.Name) outputsFixture {
	t.Helper()

	return newRuleOutputsFixture(t, jobNamespace, noRules{Store: nil})
}

// newRuleOutputsFixture returns the outputs fixture for a job of the unit
// stk-9 in jobNamespace, with the rule store rules.
func newRuleOutputsFixture(t *testing.T, jobNamespace namespace.Name, rules outputshare.Store) outputsFixture {
	t.Helper()

	unit, err := identity.UnitObject("pulumi", jobNamespace, "job/unit")
	if err != nil {
		t.Fatal(err)
	}

	return newOutputsFixtureWith(
		t,
		selectiveAuthorizer{deny: nil},
		jobAuthenticator{},
		func(units coreinventory.Reader) *outputsharesvc.JobReads {
			reads, readsErr := outputsharesvc.NewJobReads(
				runningJob{Store: nil, unit: unit.WithUnitID("stk-9")}, units, new(collection.Service),
				rules, nil,
			)
			if readsErr != nil {
				t.Fatal(readsErr)
			}

			return reads
		},
		jobOutputsNow,
	)
}

// TestOutputsRouteRecordsJobRefusals sends the reads that the resolver
// refuses for a job: a unit of another namespace than the job, a unit that
// does not exist, and a unit of another namespace than the path. Each one
// answers the 404 of an unknown unit and writes one denied entry that names
// the job and the check.
func TestOutputsRouteRecordsJobRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, jobNamespace, target, check, unitID string
	}{
		{"another namespace", "globex", outputsTofu, outputshare.CheckCaller, "ws-1"},
		{"unknown unit", "acme", "/api/dustpan/v1/namespaces/acme/units/ws-404/outputs", outputshare.CheckProducer, "ws-404"},
		{"unit of another path", "acme", outputsOther, outputshare.CheckProducer, "ws-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newJobOutputsFixture(t, namespace.Name(tc.jobNamespace))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, http.NoBody)
			req.Header.Set("Authorization", "token job-token")
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "job-1") {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}

			if f.source.reads != 0 {
				t.Fatalf("read %d outputs", f.source.reads)
			}

			f.audit.mu.Lock()
			defer f.audit.mu.Unlock()

			if len(f.audit.entries) != 1 {
				t.Fatalf("entries = %+v, want one", f.audit.entries)
			}

			e := f.audit.entries[0]
			if e.Namespace != "acme" || e.Outcome != audit.OutcomeDenied || e.JobID != "job-1" || e.TokenID != "jt-1" ||
				e.ObjectID != tc.unitID ||
				!strings.Contains(
					e.Reason,
					"check "+tc.check+" for job job-1 on unit "+tc.unitID+" of namespace acme",
				) {
				t.Fatalf("refusal entry: %+v", e)
			}
		})
	}
}
