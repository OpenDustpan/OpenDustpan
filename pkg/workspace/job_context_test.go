package workspace_test

import (
	"context"

	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// asJob returns the context of a request that the first attempt of the job made with
// its job token.
func asJob(ctx context.Context, job string) context.Context {
	return asAttempt(ctx, job, identity.NewJobAttempt("op-"+job, 1))
}

// asAttempt returns the context of a request that the attempt of the job made with
// its job token.
func asAttempt(ctx context.Context, job string, attempt identity.JobAttempt) context.Context {
	ctx = jobattempt.WithRequest(ctx)
	jobattempt.Bind(ctx, job, attempt)

	return workspace.WithJob(ctx, job)
}
