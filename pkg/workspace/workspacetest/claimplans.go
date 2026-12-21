package workspacetest

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ClaimPlanJob is one runner job that a ClaimPlans backend holds.
type ClaimPlanJob struct {
	// ID is the ID of the job.
	ID string
	// Namespace and Workspace name the workspace of the job.
	Namespace namespace.Name
	Workspace workspace.ID
	// Plans are the readable plans of the plan phases of the job, oldest first.
	// An empty text is a phase that stored no plan. The ID of the plan at the
	// index i is ClaimPlanID(ID, i).
	Plans []string
}

// ClaimPlanID returns the ID that a backend gives the plan at the index i of the
// job.
func ClaimPlanID(job string, i int) string { return "pln-" + job + "-" + strconv.Itoa(i) }

// ClaimPlansFactory returns an adapter over a backend that holds jobs.
type ClaimPlansFactory func(t *testing.T, jobs []ClaimPlanJob) workspace.ClaimPlans

// Values of the cases of RunClaimPlans.
const (
	claimPlanJobID = "job-plan"
	claimPlanNS    = namespace.Name("acme")
	claimPlanWS    = workspace.ID("ws-plan")

	// claimPlanManaged is a complete plan with one managed resource.
	claimPlanManaged = `{"format_version":"1.2","configuration":{"root_module":{"resources":[` +
		`{"address":"aws_instance.a","mode":"managed"}]}}}`
	// claimPlanData is a complete plan that reads a data source in a module.
	claimPlanData = `{"format_version":"1.2","configuration":{"root_module":{"module_calls":{"m":{"module":` +
		`{"resources":[{"address":"data.aws_ami.a","mode":"data"}]}}}}}}`
)

// claimPlanCase is one question of RunClaimPlans with its answer.
type claimPlanCase struct {
	jobs []ClaimPlanJob
	ns   namespace.Name
	ws   workspace.ID
	job  string
	want bool
	err  error
}

// claimPlanJobWith returns the job of the cases with the plans.
func claimPlanJobWith(plans ...string) []ClaimPlanJob {
	return []ClaimPlanJob{{ID: claimPlanJobID, Namespace: claimPlanNS, Workspace: claimPlanWS, Plans: plans}}
}

// claimPlanCases returns the cases of RunClaimPlans by name.
func claimPlanCases() map[string]claimPlanCase {
	return map[string]claimPlanCase{
		"managed resources only": {
			claimPlanJobWith(claimPlanManaged), claimPlanNS, claimPlanWS, claimPlanJobID, false, nil,
		},
		"a data source in a module": {
			claimPlanJobWith(claimPlanData), claimPlanNS, claimPlanWS, claimPlanJobID, true, nil,
		},
		"the newest plan counts: data": {
			claimPlanJobWith(claimPlanManaged, claimPlanData), claimPlanNS, claimPlanWS, claimPlanJobID, true, nil,
		},
		"the newest plan counts: managed": {
			claimPlanJobWith(claimPlanData, claimPlanManaged), claimPlanNS, claimPlanWS, claimPlanJobID, false, nil,
		},
		"the newest phase has no plan": {
			claimPlanJobWith(claimPlanManaged, ""), claimPlanNS, claimPlanWS, claimPlanJobID, false,
			workspace.ErrClaimPlanUnproven,
		},
		"no plan": {
			claimPlanJobWith(""), claimPlanNS, claimPlanWS, claimPlanJobID, false, workspace.ErrClaimPlanUnproven,
		},
		"a malformed plan": {
			claimPlanJobWith(`{"format_version":`), claimPlanNS, claimPlanWS, claimPlanJobID, false,
			workspace.ErrClaimPlanUnproven,
		},
		"an unknown job": {
			claimPlanJobWith(
				claimPlanManaged,
			),
			claimPlanNS,
			claimPlanWS,
			"job-other",
			false,
			workspace.ErrClaimPlanUnproven,
		},
		"no job": {
			claimPlanJobWith(claimPlanManaged), claimPlanNS, claimPlanWS, "", false, workspace.ErrClaimPlanUnproven,
		},
		"the job of another workspace": {
			claimPlanJobWith(claimPlanManaged), claimPlanNS, "ws-other", claimPlanJobID, false,
			workspace.ErrClaimPlanUnproven,
		},
		"no workspace": {
			claimPlanJobWith(claimPlanManaged), claimPlanNS, "", claimPlanJobID, false, workspace.ErrClaimPlanUnproven,
		},
		"the job of another namespace": {
			claimPlanJobWith(claimPlanManaged), "globex", claimPlanWS, claimPlanJobID, false,
			workspace.ErrClaimPlanUnproven,
		},
	}
}

// RunClaimPlans runs the conformance suite of the port workspace.ClaimPlans
// against the adapters that newPlans returns.
func RunClaimPlans(t *testing.T, newPlans ClaimPlansFactory) {
	t.Helper()

	for name, tc := range claimPlanCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var want workspace.ClaimPlan
			if tc.err == nil {
				want = workspace.ClaimPlan{
					ID: ClaimPlanID(tc.job, len(tc.jobs[0].Plans)-1), ReadsDataSource: tc.want,
				}
			}

			got, err := newPlans(t, tc.jobs).ReadClaimPlan(t.Context(), tc.ns, tc.ws, tc.job)
			if got != want || !errors.Is(err, tc.err) {
				t.Fatalf("ReadClaimPlan = %v, %v, want %v, %v", got, err, want, tc.err)
			}
		})
	}

	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		got, err := newPlans(
			t,
			claimPlanJobWith(claimPlanManaged),
		).ReadClaimPlan(ctx, claimPlanNS, claimPlanWS, claimPlanJobID)
		if got != (workspace.ClaimPlan{ID: "", ReadsDataSource: false}) || !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadClaimPlan = %v, %v, want context.Canceled", got, err)
		}
	})
}

// ManagedPlans returns a ClaimPlans that answers for each job with a plan of
// managed resources alone. It serves the tests of the rules that compare claims
// by their addresses. The ID of the plan is ManagedPlanID of the job.
//
//nolint:ireturn // A test of code that uses the port takes the port.
func ManagedPlans() workspace.ClaimPlans { return managedPlans{} }

// ManagedPlanID returns the ID of the plan that ManagedPlans gives the job.
func ManagedPlanID(job string) string { return ClaimPlanID(job, 0) }

// managedPlans implements ManagedPlans.
type managedPlans struct{}

func (managedPlans) ReadClaimPlan(
	_ context.Context, _ namespace.Name, _ workspace.ID, jobID string,
) (workspace.ClaimPlan, error) {
	return workspace.ClaimPlan{ID: ManagedPlanID(jobID), ReadsDataSource: false}, nil
}
