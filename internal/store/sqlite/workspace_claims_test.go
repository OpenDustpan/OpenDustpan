package sqlite_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// TestClaimStoreConformance runs the claim conformance suite against SQLite.
func TestClaimStoreConformance(t *testing.T) {
	t.Parallel()

	workspacetest.RunClaimStore(t, func(t *testing.T) workspacetest.ClaimBackend {
		t.Helper()

		return claimBackend{Store: open(t)}
	})
}

// claimBackend is a store that also creates a job for the claim suite.
type claimBackend struct {
	*sqlite.Store
}

func (b claimBackend) CreatePlannedJob(ctx context.Context, j *job.Job, fence namespace.Fence) error {
	_, _, err := b.Jobs().Create(ctx, *j, nil, fence, []audit.Entry{workspacetest.JobEntry(j)})

	return err
}
