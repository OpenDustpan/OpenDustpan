package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// TestDamagedClaimTouchFailsClosed writes touch rows that no port writes
// straight to the database: a touch of every address that names an address,
// a touch with null addresses, and a touch with no address. The read of each
// fails, so a registration on the workspace fails and stores no claim, and
// never reads the damaged row as no touch.
func TestDamagedClaimTouchFailsClosed(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name      string
		addresses string
		all       int
	}{
		{"every address with a named address", `["aws_instance.a"]`, 1},
		{"null addresses", `null`, 0},
		{"no address", `[]`, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			wantDamagedTouchRefused(t, c.addresses, c.all)
		})
	}
}

// wantDamagedTouchRefused writes one damaged touch row, then registers a
// claim on the workspace and fails the test unless the registration fails
// with ErrClaimRow and stores no claim.
func wantDamagedTouchRefused(t *testing.T, addresses string, all int) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	copyTemplate(t, path)

	s := openPath(t, path)
	fence, ws := workspacetest.SeedClaimWorkspace(t, s)

	conn, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the second handle: %v", closeErr)
		}
	})

	const insert = `INSERT INTO workspace_claim_touches
(workspace_id, seq, version_id, addresses, finalized_at_ms, all_addresses) VALUES (?, 1, 'sv-9', ?, 9, ?)`

	if _, err = conn.ExecContext(t.Context(), insert, ws.String(), addresses, all); err != nil {
		t.Fatalf("insert the damaged touch: %v", err)
	}

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: s, Versions: s, Deleted: s, Manual: nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         s, Clock: nil, Now: time.Now, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	_, err = registry.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, WorkspaceID: ws, Base: "sv-acme", Addresses: []string{"aws_instance.b"},
		Replace: false, Principal: "ada", JobID: "", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
	}, fence)
	if !errors.Is(err, codec.ErrClaimRow) {
		t.Fatalf("register over a damaged touch = %v, want ErrClaimRow", err)
	}

	if got, listErr := registry.List(t.Context(), ws); listErr != nil || len(got) != 0 {
		t.Fatalf("claims after the refusal = %+v, %v, want none", got, listErr)
	}
}
