package workspace

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrClaimPlanUnproven reports a job whose stored plan does not prove what an
// apply claim asks: the job or its plan is missing, the job is on another
// workspace, or the plan cannot be read completely.
var ErrClaimPlanUnproven = errors.New("the stored plan of the job proves nothing")

// ClaimPlans is the port that reads the stored plan of a runner job for its
// apply claim. The plan comes from the server and never from the register
// request. The runner of the job uploaded it, so the answer is as good as the
// readable plan of that runner: the server cannot compare the readable plan
// with the plan that the runner applies. An adapter runs the conformance suite
// workspacetest.RunClaimPlans.
type ClaimPlans interface {
	// ReadClaimPlan reads the newest stored plan of the job, and reports whether
	// it reads a data source, in any module. The job must be on the workspace ws
	// of the namespace ns.
	//
	// It returns a plan with no data source only for a complete plan that holds
	// managed resources alone. It returns an error that matches
	// ErrClaimPlanUnproven for a job or a plan that is missing, belongs to
	// another workspace or cannot be read completely, and an error that matches
	// the error of ctx when ctx ended. The caller treats an error that is not
	// the end of its context as a plan that reads a data source. The text of an
	// error holds no value of the plan.
	ReadClaimPlan(ctx context.Context, ns namespace.Name, ws ID, jobID string) (ClaimPlan, error)
}

// ClaimPlan is what a stored plan says about the apply claim of its job.
type ClaimPlan struct {
	// ID is the ID of the stored plan. A job that plans again gets another plan
	// with another ID, so the answer holds for this plan only.
	ID string
	// ReadsDataSource reports that the plan reads a data source.
	ReadsDataSource bool
}
