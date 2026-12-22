// Package claimplantest is the conformance suite of the port that reads the
// stored plan of a runner job for its apply claim.
package claimplantest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Plans is the port under test. claimplan.Reader documents its method.
type Plans interface {
	ReadClaimPlan(
		ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string,
	) (planID string, readsData bool, err error)
}

// Job is one runner job that a backend of the port holds.
type Job struct {
	// ID is the ID of the job.
	ID string
	// Namespace and Workspace name the workspace of the job.
	Namespace namespace.Name
	Workspace workspace.ID
	// Plans are the readable plans of the plan phases of the job, oldest first.
	// An empty text is a phase that stored no plan. The ID of the plan at the
	// index i is PlanID(ID, i).
	Plans []string
}

// PlanID returns the ID that a backend gives the plan at the index i of the
// job.
func PlanID(job string, i int) string { return "pln-" + job + "-" + strconv.Itoa(i) }

// Factory returns an adapter over a backend that holds jobs.
type Factory func(t *testing.T, jobs []Job) Plans

// Values of the cases of Run.
const (
	suiteJob       = "job-plan"
	suiteNamespace = namespace.Name("acme")
	suiteWorkspace = workspace.ID("ws-plan")

	// planManaged is a complete plan with one managed resource.
	planManaged = `{"format_version":"1.2","configuration":{"root_module":{"resources":[` +
		`{"address":"aws_instance.a","mode":"managed"}]}}}`
	// planData is a complete plan that reads a data source in a module.
	planData = `{"format_version":"1.2","configuration":{"root_module":{"module_calls":{"m":{"module":` +
		`{"resources":[{"address":"data.aws_ami.a","mode":"data"}]}}}}}}`
)

// suiteCase is one question of Run with its answer.
type suiteCase struct {
	jobs []Job
	ns   namespace.Name
	ws   workspace.ID
	job  string
	want bool
	err  error
}

// jobWith returns the job of the cases with the plans.
func jobWith(plans ...string) []Job {
	return []Job{{ID: suiteJob, Namespace: suiteNamespace, Workspace: suiteWorkspace, Plans: plans}}
}

// wantID returns the ID of the newest plan of the job, also when the plan cannot
// be read. It is empty when the question finds no plan.
func (tc *suiteCase) wantID() string {
	held := tc.jobs[0]
	last := len(held.Plans) - 1

	if tc.job != held.ID || tc.ns != held.Namespace || tc.ws != held.Workspace || held.Plans[last] == "" {
		return ""
	}

	return PlanID(tc.job, last)
}

// suiteCases returns the cases of Run by name.
func suiteCases() map[string]suiteCase {
	return map[string]suiteCase{
		"managed resources only": {
			jobWith(planManaged), suiteNamespace, suiteWorkspace, suiteJob, false, nil,
		},
		"a data source in a module": {
			jobWith(planData), suiteNamespace, suiteWorkspace, suiteJob, true, nil,
		},
		"the newest plan counts: data": {
			jobWith(planManaged, planData), suiteNamespace, suiteWorkspace, suiteJob, true, nil,
		},
		"the newest plan counts: managed": {
			jobWith(planData, planManaged), suiteNamespace, suiteWorkspace, suiteJob, false, nil,
		},
		"the newest phase has no plan": {
			jobWith(planManaged, ""), suiteNamespace, suiteWorkspace, suiteJob, false,
			claimplan.ErrUnproven,
		},
		"no plan": {
			jobWith(""), suiteNamespace, suiteWorkspace, suiteJob, false, claimplan.ErrUnproven,
		},
		"a malformed plan": {
			jobWith(`{"format_version":`), suiteNamespace, suiteWorkspace, suiteJob, false,
			claimplan.ErrUnproven,
		},
		"an unknown job": {
			jobWith(
				planManaged,
			),
			suiteNamespace,
			suiteWorkspace,
			"job-other",
			false,
			claimplan.ErrUnproven,
		},
		"no job": {
			jobWith(planManaged), suiteNamespace, suiteWorkspace, "", false, claimplan.ErrUnproven,
		},
		"the job of another workspace": {
			jobWith(planManaged), suiteNamespace, "ws-other", suiteJob, false,
			claimplan.ErrUnproven,
		},
		"no workspace": {
			jobWith(planManaged), suiteNamespace, "", suiteJob, false, claimplan.ErrUnproven,
		},
		"the job of another namespace": {
			jobWith(planManaged), "globex", suiteWorkspace, suiteJob, false,
			claimplan.ErrUnproven,
		},
	}
}

// Run runs the conformance suite of the port against the adapters that newPlans
// returns.
func Run(t *testing.T, newPlans Factory) {
	t.Helper()

	for name, tc := range suiteCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			want := tc.wantID()

			got, data, err := newPlans(t, tc.jobs).ReadClaimPlan(t.Context(), tc.ns, tc.ws, tc.job)
			if got != want || data != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("ReadClaimPlan = %q, %t, %v, want %q, %t, %v", got, data, err, want, tc.want, tc.err)
			}
		})
	}

	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		plans := newPlans(t, jobWith(planManaged))

		got, data, err := plans.ReadClaimPlan(ctx, suiteNamespace, suiteWorkspace, suiteJob)
		if got != "" || data || !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadClaimPlan = %q, %t, %v, want context.Canceled", got, data, err)
		}
	})
}

// FixedPlans answers for each job with a plan that reads a data source, or not.
type FixedPlans bool

const (
	// Managed answers with a plan of managed resources alone. It serves the
	// tests of the rules that compare claims by their addresses.
	Managed FixedPlans = false
	// DataSource answers with a plan that reads a data source.
	DataSource FixedPlans = true
)

// ManagedID returns the ID of the plan that FixedPlans gives the job.
func ManagedID(job string) string { return PlanID(job, 0) }

// ReadClaimPlan implements Plans.
func (p FixedPlans) ReadClaimPlan(
	ctx context.Context, _ namespace.Name, _ workspace.ID, jobID string,
) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, fmt.Errorf("read the plan of job %s: %w", jobID, err)
	}

	return ManagedID(jobID), bool(p), nil
}
