package sqlite

import "opendustpan.org/opendustpan/pkg/backup"

// sqliteLocalUserBackupTables holds the backup columns of the table of local
// users, of the table of session generations, of the table of passkeys and of
// the table of TOTP factors, in the order of backup.Tables.
func sqliteLocalUserBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "local_users",
			columns: []string{
				"id", backupColPrincipalID, "user_name", "password_hash", "password_set_at_ms", "change_required",
				"demo", backupColCreatedBy, backupColCreatedAtMs,
			},
		},
		{
			table:   "principal_session_generations",
			columns: []string{backupColPrincipalID, "generation"},
		},
		{
			table: "passkeys",
			columns: []string{
				"id",
				backupColPrincipalID,
				backupColName,
				"credential_id",
				"public_key",
				"transports",
				"aaguid",
				"sign_count",
				"backup_eligible",
				backupColCreatedAtMs,
				"last_used_at_ms",
				"suspended_at_ms",
			},
		},
		{
			table: backup.TableMFATOTPFactors,
			columns: []string{
				"id", backupColPersonID, backupColSealed, "pending", "pending_until_ms", "last_step",
				backupColFailures, "locked_until_ms", "disabled", "sign_in_failures", "sign_in_locked_until_ms",
			},
		},
	}
}

// The columns of the tables of the second factor that more than one list
// names.
const (
	backupColPersonID  = "person_id"
	backupColFailures  = "failures"
	backupColCount     = "count"
	backupColSourceIP  = "source_ip"
	backupColUserAgent = "user_agent"
	backupColMethod    = "method"
)

// sqliteMFAControlColumns holds the columns of the table of the TOTP attempts,
// which a backup leaves out and a restore keeps for the factors that the
// restored data holds.
func sqliteMFAControlColumns() []string {
	return []string{
		"id", backupColPersonID, "totp_id", backupColCount, backupColAtMs, backupColExpiresAtMs, "consumed_at_ms",
	}
}

// sqliteMFAEmptiedTables lists the columns of the tables of the pending
// sign-ins and of the recovery codes, which a backup leaves out and a restore
// leaves empty.
func sqliteMFAEmptiedTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableMFAPendingSignIns,
			columns: []string{
				backupColDigest, "id", backupColPersonID, backupColMethod, backupColSourceIP, backupColUserAgent,
				"first_at_ms", backupColFailures, "enrolls_only", backupColCreatedAtMs, backupColExpiresAtMs,
			},
		},
		{
			table:   backup.TableMFARecoveryCodes,
			columns: []string{backupColPersonID, backupColDigest},
		},
	}
}

// sqlitePasskeyChallengeColumns holds the columns of the table of open
// passkey ceremonies, which a backup leaves out.
func sqlitePasskeyChallengeColumns() []string {
	return []string{
		backupColDigest, backupColKind, backupColPrincipalID, "pending_id", "session_id", "source",
		"source_group", backupColCreatedAtMs, "expires_at_ms",
	}
}

// sqliteLocalUserResetColumns holds the columns of the table of reset codes,
// which a backup leaves out.
func sqliteLocalUserResetColumns() []string {
	return []string{
		"id", "user_id", backupColPrincipalID, "digest", "purpose", backupColCreatedBy, backupColReason,
		"revoke_access_tokens", backupColCreatedAtMs, "expires_at_ms",
	}
}
