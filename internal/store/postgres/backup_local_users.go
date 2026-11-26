package postgres

import "opendustpan.org/opendustpan/pkg/backup"

// pgCopyLocalUserTables holds the COPY columns of the table of local users,
// of the table of session generations, of the table of passkeys and of the
// table of TOTP factors, in the order of backup.Tables.
func pgCopyLocalUserTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "local_users",
			columns: []string{
				"id", pgColPrincipalID, "user_name", "password_hash", "password_set_at_ms", "change_required", "demo",
				pgColCreatedBy, pgColCreatedAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table:   "principal_session_generations",
			columns: []string{pgColPrincipalID, "generation"},
			orderBy: []string{pgColPrincipalID},
		},
		{
			table: "passkeys",
			columns: []string{
				"id", pgColPrincipalID, pgColName, "credential_id", "public_key", "transports", "aaguid", "sign_count",
				"backup_eligible", pgColCreatedAtMs, "last_used_at_ms", "suspended_at_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableMFATOTPFactors,
			columns: []string{
				"id", pgColPersonID, pgColSealed, "pending", "pending_until_ms", "last_step", pgColFailures,
				"locked_until_ms", "disabled", "sign_in_failures", "sign_in_locked_until_ms",
			},
			orderBy: []string{"id"},
		},
	}
}

// The columns of the tables of the second factor that more than one list
// names.
const (
	pgColPersonID  = "person_id"
	pgColFailures  = "failures"
	pgColCount     = "count"
	pgColSourceIP  = "source_ip"
	pgColUserAgent = "user_agent"
	pgColMethod    = "method"
)

// pgMFAControlTables lists the table of the TOTP attempts, which a backup
// leaves out and a restore keeps for the factors that the restored data holds.
func pgMFAControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableMFATOTPAttempts,
			columns: []string{
				"id", pgColPersonID, "totp_id", pgColCount, pgColAtMs, pgColExpiresAtMs, "consumed_at_ms",
			},
			orderBy: []string{"id"},
		},
	}
}

// pgMFAEmptiedTables lists the tables of the pending sign-ins and of the
// recovery codes, which a backup leaves out and a restore leaves empty.
func pgMFAEmptiedTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableMFAPendingSignIns,
			columns: []string{
				pgColDigest, "id", pgColPersonID, pgColMethod, pgColSourceIP, pgColUserAgent, "first_at_ms",
				pgColFailures, "enrolls_only", pgColCreatedAtMs, pgColExpiresAtMs,
			},
			orderBy: []string{pgColDigest},
		},
		{
			table:   backup.TableMFARecoveryCodes,
			columns: []string{pgColPersonID, pgColDigest},
			orderBy: []string{pgColPersonID, pgColDigest},
		},
	}
}

// pgPasskeyChallengeColumns holds the columns of the table of open passkey
// ceremonies, which a backup leaves out.
func pgPasskeyChallengeColumns() []string {
	return []string{
		pgColDigest, pgColKind, pgColPrincipalID, "pending_id", "session_id", pgColSource, "source_group",
		pgColCreatedAtMs, "expires_at_ms",
	}
}

// pgLocalUserResetColumns holds the columns of the table of reset codes, which
// a backup leaves out.
func pgLocalUserResetColumns() []string {
	return []string{
		"id", "user_id", pgColPrincipalID, "digest", "purpose", pgColCreatedBy, "reason", "revoke_access_tokens",
		pgColCreatedAtMs, "expires_at_ms",
	}
}
