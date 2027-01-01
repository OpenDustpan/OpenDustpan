package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// TestRecordClientSerialNeedsAnAcceptedClaim calls the record of the client
// serial with the row of a live claim, below the read that refuses a claim that
// ended. A claim that ended and an unknown claim give ErrClaimEnded and keep
// the stored serial. The record for the accepted claim goes in.
func TestRecordClientSerialNeedsAnAcceptedClaim(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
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

	record := func(id string, serial int64) error {
		var live db.GetLiveClaimOfStateVersionRow

		live.ID, live.ClientSerial, live.LastClientSerial, live.BaseSerial = id, serial, -1, 1

		return recordClientSerial(t.Context(), s.queries, &live)
	}

	if err = record(claim.ID, 7); err != nil {
		t.Fatalf("record for the accepted claim: %v", err)
	}

	if err = record("clm-unknown", 8); !errors.Is(err, workspace.ErrClaimEnded) {
		t.Errorf("record for an unknown claim = %v, want ErrClaimEnded", err)
	}

	if _, err = s.EndClaimsByJob(t.Context(), fence, "job-1", workspace.ClaimEndedByJob, claim.StartedAt); err != nil {
		t.Fatalf("end the claim: %v", err)
	}

	if err = record(claim.ID, 9); !errors.Is(err, workspace.ErrClaimEnded) {
		t.Errorf("record for a claim that ended = %v, want ErrClaimEnded", err)
	}

	var stored int64

	const read = "SELECT last_client_serial FROM workspace_claims WHERE id = ?"
	if err = s.conn.QueryRowContext(t.Context(), read, claim.ID).Scan(&stored); err != nil || stored != 7 {
		t.Fatalf("stored client serial = %d, %v; want 7", stored, err)
	}
}
