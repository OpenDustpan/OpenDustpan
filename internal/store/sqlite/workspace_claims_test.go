package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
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

func TestStrictWaitStore(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0).UTC()
	s, path := openClaimsStoreAt(t, at)
	ws, fence, head := workspacetest.SeedClaimWait(t, claimBackend{Store: s})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openPath(t, path)
	read := func() ([]workspace.ClaimWait, error) {
		var rows []workspace.ClaimWait
		err := reopened.WithClaims(t.Context(), ws, fence, func(tx workspace.ClaimTx) error {
			var err error
			rows, err = tx.Waits(t.Context())
			return err
		})
		return rows, err
	}
	rows, err := read()
	if err != nil || len(rows) != 2 || rows[0] != head {
		t.Fatalf("reopened FIFO: %v", err)
	}
	execRawSQL(t, path, "UPDATE workspace_claim_waits SET principal = 'canary' WHERE seq = 2")
	if rows, err = read(); !errors.Is(err, workspace.ErrInvalidWait) || len(rows) != 0 {
		t.Fatal("corrupt tail exposed queue")
	}
}

func TestStrictWaitSuppressedInsert(t *testing.T) {
	t.Parallel()

	s, path := openClaimsStoreAt(t, time.Unix(1_800_000_000, 0).UTC())
	execRawSQL(
		t,
		path,
		`CREATE TRIGGER skip_wait BEFORE INSERT ON workspace_claim_waits BEGIN SELECT RAISE(IGNORE); END`,
	)
	workspacetest.CheckWaitInsertRollback(t, claimBackend{Store: s})
}
