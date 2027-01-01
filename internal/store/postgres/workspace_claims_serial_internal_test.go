package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// lockNotAvailable is the SQLSTATE of a lock that lock_timeout ended the wait
// for.
const lockNotAvailable = "55P03"

// registerSerialClaim seeds a workspace with a base version and registers the
// claim of job-1 on it. It returns the claim and the fence of the namespace.
func registerSerialClaim(t *testing.T, s *Store) (workspace.Claim, namespace.Fence) {
	t.Helper()

	fence, ws := workspacetest.SeedClaimWorkspace(t, s)

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: s, Versions: s, Deleted: s, Manual: nil, Store: s, Clock: nil, Now: time.Now, Lease: 0,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	claim, err := registry.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: true, WorkspaceID: ws, Base: "sv-acme", Addresses: []string{"aws_instance.a"}, Replace: false,
		Principal: "ada", JobID: "job-1", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
	}, fence)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	return claim, fence
}

// TestLiveClaimReadLocksTheClaimRow proves the lock of the claim row on its
// own. The transaction of the read does not hold the namespace row, and the
// other writer does not ask for it. The writer cannot update the claim until
// the transaction ends. The lock stays for the whole wait, so the timeout of
// the writer does not depend on the speed of the machine.
func TestLiveClaimReadLocksTheClaimRow(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	claim, _ := registerSerialClaim(t, s)

	const bind = "UPDATE state_versions SET origin_job = 'job-1' WHERE id = 'sv-acme'"
	if _, err := s.pool.Exec(t.Context(), bind); err != nil {
		t.Fatalf("bind the version to the job: %v", err)
	}

	err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error {
		live, readErr := s.queries.WithTx(tx).GetLiveClaimOfStateVersion(
			t.Context(), db.GetLiveClaimOfStateVersionParams{ClaimID: claim.ID, VersionID: "sv-acme"},
		)
		if readErr != nil {
			return fmt.Errorf("read the live claim: %w", readErr)
		}

		if live.ID != claim.ID {
			t.Errorf("live claim = %s, want %s", live.ID, claim.ID)
		}

		writeErr := touchClaimRow(t.Context(), s, claim.ID)
		if pgErr, ok := errors.AsType[*pgconn.PgError](writeErr); !ok || pgErr.Code != lockNotAvailable {
			t.Errorf("update of the locked claim = %v, want SQLSTATE %s", writeErr, lockNotAvailable)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("transaction of the read: %v", err)
	}

	if err = touchClaimRow(t.Context(), s, claim.ID); err != nil {
		t.Fatalf("update after the transaction: %v", err)
	}
}

// touchClaimRow updates the claim id in a transaction of its own that takes no
// other lock and waits a short time only. It changes no value.
func touchClaimRow(ctx context.Context, s *Store, id string) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '200ms'"); err != nil {
			return fmt.Errorf("set lock timeout: %w", err)
		}

		const touch = "UPDATE workspace_claims SET renewed_at_ms = renewed_at_ms WHERE id = $1"

		tag, err := tx.Exec(ctx, touch, id)
		if err != nil {
			return fmt.Errorf("update claim: %w", err)
		}

		if tag.RowsAffected() != 1 {
			return workspace.ErrClaimNotFound
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("touch claim: %w", err)
	}

	return nil
}

// TestRecordClientSerialNeedsAnAcceptedClaim calls the record of the client
// serial with the row of a live claim, below the read that refuses a claim that
// ended. A claim that ended and an unknown claim give ErrClaimEnded and keep
// the stored serial. The record for the accepted claim goes in.
func TestRecordClientSerialNeedsAnAcceptedClaim(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	claim, fence := registerSerialClaim(t, s)

	record := func(id string, serial int64) error {
		var live db.GetLiveClaimOfStateVersionRow

		live.ID, live.ClientSerial, live.LastClientSerial, live.BaseSerial = id, serial, -1, 1

		return recordClientSerial(t.Context(), s.queries, &live)
	}

	if err := record(claim.ID, 7); err != nil {
		t.Fatalf("record for the accepted claim: %v", err)
	}

	if err := record("clm-unknown", 8); !errors.Is(err, workspace.ErrClaimEnded) {
		t.Errorf("record for an unknown claim = %v, want ErrClaimEnded", err)
	}

	_, err := s.EndClaimsByJob(t.Context(), fence, "job-1", workspace.ClaimEndedByJob, claim.StartedAt)
	if err != nil {
		t.Fatalf("end the claim: %v", err)
	}

	if err = record(claim.ID, 9); !errors.Is(err, workspace.ErrClaimEnded) {
		t.Errorf("record for a claim that ended = %v, want ErrClaimEnded", err)
	}

	var stored int64

	const read = "SELECT last_client_serial FROM workspace_claims WHERE id = $1"
	if err = s.pool.QueryRow(t.Context(), read, claim.ID).Scan(&stored); err != nil || stored != 7 {
		t.Fatalf("stored client serial = %d, %v; want 7", stored, err)
	}
}
