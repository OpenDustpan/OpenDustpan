package sqlite_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestDamagedJobBackup runs the suite of a backup with a job row that the
// server cannot read.
func TestDamagedJobBackup(t *testing.T) {
	t.Parallel()

	storetest.RunDamagedJobBackup(t, func(t *testing.T, target blob.Store) storetest.DamagedJobBackup {
		t.Helper()

		targetFS, ok := target.(*fs.Store)
		if !ok {
			t.Fatal("the backup target is not a file system store")
		}

		st := openUnmanagedBackupStore(t)
		backups, restores := unmanagedBackupServices(t, st, openUnmanagedBlobs(t).live, targetFS)

		return storetest.DamagedJobBackup{
			Namespaces: st, Audit: st, Jobs: st.Jobs(), Backups: backups, Restores: restores,
			Insert: func(ctx context.Context, row storetest.DamagedJobRow) error {
				return insertRawJob(ctx, t, st.path, row)
			},
		}
	})
}

// insertRawJob writes row to the database at path through a second handle.
func insertRawJob(ctx context.Context, t *testing.T, path string, row storetest.DamagedJobRow) error {
	t.Helper()

	conn, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the second handle: %v", closeErr)
		}
	}()

	_, err = conn.ExecContext(ctx,
		`INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms)
VALUES (?, ?, ?, ?, ?, '', 0, 0, '', '', 1, ?, ?, ?, ?)`,
		row.ID, string(row.Namespace), row.Unit, row.Seq, string(row.State), row.Body, row.CreatedMs, row.ChangedMs,
		row.ChangedMs)
	if err != nil {
		return fmt.Errorf("insert job %s: %w", row.ID, err)
	}

	return nil
}
