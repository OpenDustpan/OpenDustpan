package postgres

import "opendustpan.org/opendustpan/pkg/backup"

// pgSourceSnapshotTables lists the tables of the source snapshots: a backup
// leaves them out with the blobs that they name, and a restore empties them.
func pgSourceSnapshotTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   backup.TableSourceSnapshotJobs,
			columns: []string{"snapshot_id", pgColJobID, "linked_at_ms"},
			orderBy: []string{"snapshot_id", pgColJobID},
		},
		{
			table: backup.TableSourceSnapshots,
			columns: []string{
				"id", pgColNamespaceID, "snapshot_key", "request", pgColState, "pack_blob", "pack_sha256",
				"pack_size", pgColReason, pgColCreatedAtMs, pgColEndedAtMs,
			},
			orderBy: []string{"id"},
		},
	}
}
