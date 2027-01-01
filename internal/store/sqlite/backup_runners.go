package sqlite

// Column names that more than one runner table holds.
const (
	backupColSHA256      = "sha256"
	backupColRevokedAtMs = "revoked_at_ms"
	backupColOperationID = "operation_id"
	backupColToken       = "token"
)

// sqliteRunnerBackupTables holds the backup columns of the tables of runner
// pools, join tokens and runners, in the order of backup.Tables.
func sqliteRunnerBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "runner_pools",
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColName,
				backupColPurpose,
				"lease_ms",
				"concurrency",
				"isolation",
				"git_mode",
				"git_helper",
				"pod_check",
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
			},
		},
		{
			table: "runner_pool_proxy_settings",
			columns: []string{
				backupColPoolID,
				"allowed_ranges",
				"upstream_url",
				"credential",
				backupColVersion,
				backupColUpdatedBy,
				backupColUpdatedAtMs,
			},
		},
		{
			table: "runner_join_tokens",
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColPoolID,
				backupColSHA256,
				backupColCreatedBy,
				backupColCreatedAtMs,
				backupColExpiresAtMs,
				backupColUsedAtMs,
				"used_by",
				backupColRevokedAtMs,
			},
		},
		{
			table: "runners",
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColPoolID,
				backupColName,
				backupColKind,
				"isolation",
				"labels",
				"release",
				"key_public",
				backupColKeyCreatedAtMs,
				"previous_key_public",
				"previous_key_created_at_ms",
				"rotated_at_ms",
				"joined_with",
				"draining",
				backupColRetiredAtMs,
				"last_seen_at_ms",
				"joined_at_ms",
			},
		},
	}
}

// sqliteRunnerControlTables lists the column lists of the control tables of
// the runner protocol.
func sqliteRunnerControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   "runner_claims",
			columns: []string{backupColOperationID, backupColToken, "claimed_at_ms", backupColJobID, backupColPhase},
		},
		{
			table: "runner_handoff_tokens",
			columns: []string{
				backupColSHA256,
				backupColOperationID,
				backupColToken,
				"runner_id",
				backupColKind,
				"issued_at_ms",
				backupColExpiresAtMs,
				backupColUsedAtMs,
			},
		},
		{
			table: "runner_sessions",
			columns: []string{
				"id",
				backupColOperationID,
				backupColToken,
				"runner_id",
				backupColKind,
				"key_public",
				backupColKeyCreatedAtMs,
				backupColCreatedAtMs,
				"step_uid",
				"step_gid",
			},
		},
		{table: "runner_nonces", columns: []string{"subject", "nonce", backupColExpiresAtMs}},
	}
}
