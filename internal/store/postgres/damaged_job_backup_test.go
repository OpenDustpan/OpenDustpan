package postgres_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestDamagedJobBackup runs the suite of a backup with a job row that the
// server cannot read.
func TestDamagedJobBackup(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL damaged job backup suite", envURL)
	}

	storetest.RunDamagedJobBackup(t, func(t *testing.T, target blob.Store) storetest.DamagedJobBackup {
		t.Helper()

		st := openBackup(t, base)
		if _, err := st.ClaimKind(t.Context(), installation.KindProduction); err != nil {
			t.Fatalf("claim the installation kind: %v", err)
		}

		live, err := blobfs.Open(t.TempDir())
		if err != nil {
			t.Fatalf("open live blob store: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := live.Close(); closeErr != nil {
				t.Errorf("close live blob store: %v", closeErr)
			}
		})

		backups, restores := newRestoreAuditServices(t, st, live, target, nil)

		return storetest.DamagedJobBackup{
			Namespaces: st, Audit: st, Jobs: st.Jobs(), Backups: backups, Restores: restores,
			Insert: func(ctx context.Context, row storetest.DamagedJobRow) error {
				return insertRawJob(ctx, t, st.url, row)
			},
		}
	})
}

// insertRawJob writes row to the database at url through its own connection.
func insertRawJob(ctx context.Context, t *testing.T, url string, row storetest.DamagedJobRow) error {
	t.Helper()

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	defer func() {
		if closeErr := conn.Close(ctx); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	}()

	_, err = conn.Exec(ctx,
		`INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms)
VALUES ($1, $2, $3, $4, $5, '', 0, FALSE, '', '', 1, $6, $7, $8, $9)`,
		row.ID, string(row.Namespace), row.Unit, row.Seq, string(row.State), row.Body, row.CreatedMs, row.ChangedMs,
		row.ChangedMs)
	if err != nil {
		return fmt.Errorf("insert job %s: %w", row.ID, err)
	}

	return nil
}
