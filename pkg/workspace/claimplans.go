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
// apply claim. The plan comes from the server and never from the request, so a
// caller cannot send a smaller plan than the one that its job applies. An
// adapter runs the conformance suite workspacetest.RunClaimPlans.
type ClaimPlans interface {
	// ReadsDataSource reports whether the newest stored plan of the job reads a
	// data source, in any module. The job must be on the workspace ws of the
	// namespace ns.
	//
	// It returns false with no error only for a complete plan that holds
	// managed resources alone. It returns an error that matches
	// ErrClaimPlanUnproven for a job or a plan that is missing, belongs to
	// another workspace or cannot be read completely, and an error that matches
	// the error of ctx when ctx ended. The caller treats an error that is not
	// the end of its context as a plan that reads a data source.
	ReadsDataSource(ctx context.Context, ns namespace.Name, ws ID, jobID string) (bool, error)
}
