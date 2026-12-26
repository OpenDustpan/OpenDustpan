package sqlite

import "opendustpan.org/opendustpan/pkg/backup"

// sqliteSourceSnapshotTables lists the tables of the source snapshots: a backup
// leaves them out with the blobs that they name, and a restore empties them.
func sqliteSourceSnapshotTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   backup.TableSourceSnapshotJobs,
			columns: []string{"snapshot_id", backupColJobID, "linked_at_ms"},
		},
		{
			table: backup.TableSourceSnapshots,
			columns: []string{
				"id", backupColNamespaceID, "snapshot_key", "request", backupColState, "pack_blob", "pack_sha256",
				"pack_size", backupColReason, backupColCreatedAtMs, backupColEndedAtMs,
			},
		},
	}
}
