package postgres

import "opendustpan.org/opendustpan/pkg/backup"

// pgCopyLocalUserTables holds the COPY columns of the table of local users,
// of the table of session generations and of the table of passkeys, in the
// order of backup.Tables.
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
				"id",
				pgColPrincipalID,
				pgColName,
				"credential_id",
				pgColPublicKey,
				"transports",
				"aaguid",
				"sign_count",
				"backup_eligible",
				pgColCreatedAtMs,
				"last_used_at_ms",
				"suspended_at_ms",
			},
			orderBy: []string{"id"},
		},
	}
}

// pgPasskeyChallengeColumns holds the columns of the table of open passkey
// ceremonies, which a backup leaves out.
func pgPasskeyChallengeColumns() []string {
	return []string{
		pgColDigest, pgColKind, pgColPrincipalID, "pending_id", pgColSessionID,
		pgColCreatedAtMs, pgColExpiresAtMs,
	}
}

// pgLocalUserResetColumns holds the columns of the table of reset codes, which
// a backup leaves out.
func pgLocalUserResetColumns() []string {
	return []string{
		"id", "user_id", pgColPrincipalID, "digest", pgColPurpose, pgColCreatedBy, pgColReason, "revoke_access_tokens",
		pgColCreatedAtMs, pgColExpiresAtMs,
	}
}

// The columns of the tables of the second factors.
const (
	pgColPersonID  = "person_id"
	pgColTOTPID    = "totp_id"
	pgColFailures  = "failures"
	pgColSourceIP  = "source_ip"
	pgColUserAgent = "user_agent"
	pgColTOTPCount = "count"
	pgColMethod    = "method"
)

// pgMFAControlTables holds the columns of the table of TOTP attempts, which a
// backup leaves out and a restore keeps.
func pgMFAControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableTOTPAttempts,
			columns: []string{
				"id", pgColPersonID, pgColTOTPID, pgColTOTPCount, pgColAtMs, pgColExpiresAtMs, "consumed_at_ms",
			},
			orderBy: []string{"id"},
		},
	}
}

// pgMFAEmptiedTables holds the columns of the tables of the enrollment codes,
// the pending sign-ins and the recovery codes, which a backup leaves out and a restore empties.
func pgMFAEmptiedTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableMFAEnrollmentCodes,
			columns: []string{
				"id",
				pgColPersonID,
				pgColDigest,
				pgColCreatedBy,
				pgColReason,
				pgColCreatedAtMs,
				pgColExpiresAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableMFAPendingSignIns,
			columns: []string{
				pgColDigest,
				"id",
				pgColPersonID,
				pgColMethod,
				pgColSourceIP,
				pgColUserAgent,
				pgColFailures,
				"enrolls_only",
				pgColCreatedAtMs,
				"first_at_ms",
				pgColExpiresAtMs,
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
