package postgres_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/remoterun/remoteruntest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// remoteRunBackend adds the write of a job, which the job store has.
type remoteRunBackend struct{ *postgres.Store }

// CreateJob implements remoteruntest.Backend.
func (b remoteRunBackend) CreateJob(ctx context.Context, j *job.Job, fence namespace.Fence) error {
	if _, _, err := b.Jobs().Create(ctx, *j, nil, fence, nil); err != nil {
		return fmt.Errorf("create job: %w", err)
	}

	return nil
}

func TestRemoteRunStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	remoteruntest.RunStore(t, func(t *testing.T) remoteruntest.Backend {
		t.Helper()

		return remoteRunBackend{Store: open(t, base)}
	})
}

func TestRemoteRunBackupAndPurge(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL remote run tests", envURL)
	}

	newStore := func(t *testing.T) remoteruntest.BackupStore {
		t.Helper()

		return remoteRunBackend{Store: open(t, base)}
	}

	remoteruntest.RunBackup(t, newStore)
	remoteruntest.RunPurge(t, newStore)
}
