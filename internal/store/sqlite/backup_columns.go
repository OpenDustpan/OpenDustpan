package sqlite

import (
	"slices"

	"opendustpan.org/opendustpan/pkg/backup"
)

// Column names that more than one table of the list holds. goconst keeps
// each one a constant.
const (
	backupColEndReason    = "end_reason"
	backupColAddedAtMs    = "added_at_ms"
	backupColArrival      = "arrival"
	backupColCreatedAtMs  = "created_at_ms"
	backupColPublicKey    = "public_key"
	backupColRecordedAtMs = "recorded_at_ms"
	backupColDisplayName  = "display_name"
	backupColProviderID   = "provider_id"
	backupColCreatedBy    = "created_by"
	backupColDigest       = "digest"
	backupColPrincipalID  = "principal_id"
	backupColEndedAtMs    = "ended_at_ms"
	backupColError        = "error"
	colAttempt            = "attempt"
	backupColProbeID      = "probe_id"
	backupColName         = "name"
	backupColPurpose      = "purpose"
	backupColDescription  = "description"
	backupColIssuer       = "issuer"
	backupColNameKey      = "name_key"
	backupColNamespace    = "namespace"
	backupColNamespaceID  = "namespace_id"
	backupColBlobKey      = "blob_key"
	backupColReason       = "reason"
	backupColWrapperID    = "wrapper_id"
	backupColRetiredAtMs  = "retired_at_ms"
	backupColSequence     = "sequence"
	backupColSize         = "size"
	backupColStackID      = "stack_id"
	backupColStartedAtMs  = "started_at_ms"
	backupColState        = "state"
	backupColStatus       = "status"
	backupColUpdateID     = "update_id"
	backupColVersion      = "version"
	backupColUpdatedBy    = "updated_by"
	backupColBundleID     = "bundle_id"
	backupColUpdatedAtMs  = "updated_at_ms"
	backupColDeletedAtMs  = "deleted_at_ms"
	backupColSource       = "source"
	backupColSourceID     = "source_id"
	backupColSourceKind   = "source_kind"
	backupColGroupID      = "group_id"
	backupColKind         = "kind"
	backupColUsedAtMs     = "used_at_ms"
	backupColSubject      = "subject"
	backupColDeletedName  = "deleted_name"
	backupColTool         = "tool"
	backupColPosition     = "position"
	backupColProject      = "project"
	backupColObjectKind   = "object_kind"
	backupColObjectID     = "object_id"
	backupColAtMs         = "at_ms"
	backupColTarget       = "target"
	backupColObject       = "object"
	backupColScopeKey     = "scope_key"
	backupColUnitID       = "unit_id"
	backupColUnitTool     = "unit_tool"
	backupColRequestID    = "request_id"
	backupColExpiresAtMs  = "expires_at_ms"
	backupColOwnerID      = "owner_id"
	backupColOwnerKind    = "owner_kind"
	backupColSealed       = "sealed"
	backupColClaimID      = "claim_id"
	backupColSeq          = "seq"
	backupColJobID        = "job_id"
	backupColPoolID       = "pool_id"
	backupColEnabled      = "enabled"

	backupColPublishedAtMs = "published_at_ms"
	backupColVersionID     = "version_id"
	backupColAttempts      = "attempts"
	backupColDoneAtMs      = "done_at_ms"
	backupColPurgedAtMs    = "purged_at_ms"
)

// sqliteBackupTable is the column list of one backup table: the columns of the
// table in the SQLite schema, in schema order. The portable format names each
// column the same in both dialects (ADR 42, decision 3), so these names are the
// portable names too.
type sqliteBackupTable struct {
	table   string
	columns []string
}

// sqliteBackupTables lists the column list of every table of backup.Tables, in
// the order of backup.Tables. CheckCoverage compares each list with the live
// schema, so a migration that adds a column fails until its author adds the
// column here (ADR 42, decision 5).
//
//nolint:funlen // A constant table of column names; its length is the schema.
func sqliteBackupTables() []sqliteBackupTable {
	base := []sqliteBackupTable{
		{
			table: "namespaces",
			columns: []string{
				backupColName,
				"primary_installation",
				"failover_version",
				backupColCreatedAtMs,
				"allow_forced_writes",
				"allow_unlocked_writes",
				"id",
				"output_sharing_default",
				"source_filter",
			},
		},
		{
			table: "stacks",
			columns: []string{
				backupColNamespace,
				backupColProject,
				backupColName,
				backupColVersion,
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
				"id",
				backupColDeletedAtMs,
				backupColDeletedName,
			},
		},
		{
			table: "stack_tags",
			columns: []string{
				backupColStackID,
				backupColName,
				"value",
			},
		},
		{
			table: "updates",
			columns: []string{
				backupColStackID,
				"id",
				backupColKind,
				"dry_run",
				backupColStatus,
				backupColVersion,
				backupColRevision,
				"lease_digest",
				"lease_expires_at_ms",
				backupColCreatedAtMs,
				backupColStartedAtMs,
				backupColEndedAtMs,
				backupColCreatedBy,
				"created_by_principal_id",
				"restored_from",
				"journal_version",
				"journal_closed",
				"token_id",
				"journal_records_changed",
				backupColJobID,
				"job_operation",
				"job_claim",
				"job_fence",
				"git_head",
				"cli_version",
				"gate_basis",
				backupColEndReason,
			},
		},
		{
			table: "checkpoints",
			columns: []string{
				backupColStackID,
				backupColUpdateID,
				"lease_digest",
				"schema_version",
				backupColSequence,
				backupColDigest,
				"invalid",
				"features_json",
				"saved_at_ms",
				backupColBlobKey,
				backupColSize,
				"blob_size",
				"blob_md5",
			},
		},
		{
			table: "checkpoint_supersedes",
			columns: []string{
				backupColBlobKey,
				backupColStackID,
				backupColUpdateID,
				backupColSize,
				"superseded_at_ms",
			},
		},
		{
			table: "update_events",
			columns: []string{
				backupColStackID,
				backupColUpdateID,
				backupColSequence,
				"timestamp_ms",
				"payload",
			},
		},
		{
			table: "update_journal",
			columns: []string{
				backupColStackID,
				backupColUpdateID,
				backupColArrival,
				backupColBlobKey,
				backupColSHA256,
				"md5",
				backupColSize,
				"lowest_sequence",
				"sequence_ids",
				"operation_ids",
			},
		},
		{
			table: "update_journal_sequences",
			columns: []string{
				backupColStackID,
				backupColUpdateID,
				backupColSequence,
				backupColArrival,
				backupColSHA256,
			},
		},
		{
			table: "update_journal_refusals",
			columns: []string{
				backupColStackID,
				backupColUpdateID,
				backupColArrival,
				"sequence_ids",
				"status",
				backupColReason,
			},
		},
		{
			table: "secret_keys",
			columns: []string{
				backupColNamespace,
				backupColStackID,
				backupColWrapperID,
				"ciphertext",
				backupColCreatedAtMs,
			},
		},
		{
			table: "inventory",
			columns: []string{
				backupColNamespace,
				backupColTool,
				backupColName,
				backupColUnitID,
				backupColDisplayName,
				"last_changed_ms",
				backupColStatus,
				backupColResourceCount,
				"lock_holder",
				"lock_since_ms",
				"lock_operation",
				"last_release_lock_id",
				"last_release_holder",
				"last_release_by",
				"last_release_kind",
				"last_release_at_ms",
			},
		},
		{
			table:   "inventory_labels",
			columns: []string{backupColNamespace, backupColUnitID, "label_key", "label_value"},
		},
		{
			table: "collections",
			columns: []string{
				"id", backupColNamespace, backupColNameKey, backupColName, backupColCreatedAtMs,
			},
		},
		{
			table: "collection_members",
			columns: []string{
				backupColUnitID, backupColNamespace, "collection_key", "assigned_at_ms",
			},
		},
		{
			table: "object_context",
			columns: []string{
				backupColNamespaceID,
				backupColObjectKind,
				backupColObjectID,
				backupColTool,
				"resource_key",
				backupColSource,
				"fields",
				"warning",
				"item_id",
				"item_seq",
				"resource_deleted_at_ms",
				"marks_seq",
				backupColUpdatedAtMs,
				backupColUpdatedBy,
			},
		},
		{
			table: "object_context_owners",
			columns: []string{
				backupColNamespaceID, "owner", backupColObjectKind, backupColObjectID, "resource_key", backupColSource,
			},
		},
		{
			table: "gate_objects",
			columns: []string{
				backupColNamespaceID,
				backupColScopeKey,
				backupColKind,
				"id",
				"level",
				backupColUnitID,
				backupColVersion,
				backupColBody,
				backupColUpdatedAtMs,
			},
		},
		{
			table: "gate_references",
			columns: []string{
				"ref_kind",
				"ref_id",
				backupColNamespaceID,
				backupColScopeKey,
				backupColOwnerKind,
				"owner_id",
			},
		},
		{
			table: "gate_records",
			columns: []string{
				"id", backupColNamespaceID, "point", "change_kind", "change_id", backupColAtMs, "last_at_ms", "count",
				"refusal_key", backupColBody,
			},
		},
		{
			table: "inventory_deleted",
			columns: []string{
				backupColNamespace,
				backupColTool,
				backupColUnitID,
				backupColName,
				backupColDeletedAtMs,
				"purge_after_ms",
			},
		},
		{
			table:   "inventory_change_heads",
			columns: []string{backupColNamespaceID, "last_seq"},
		},
		{
			table: "inventory_changes",
			columns: []string{
				backupColNamespaceID, backupColSeq, backupColAtMs, backupColTool, backupColUnitID, backupColName,
				backupColDisplayName,
				backupColStatus, "collection", backupColKind, backupColResourceCount,
			},
		},
		{
			table: "blob_purges",
			columns: []string{
				backupColTool,
				backupColUnitID,
				backupColNamespaceID,
				backupColPurgedAtMs,
			},
		},
	}

	audit := []sqliteBackupTable{
		{
			table: "audit_entries",
			columns: []string{
				backupColNamespace,
				backupColSequence,
				backupColSubject,
				"idp_subject",
				"token_id",
				"action",
				backupColObject,
				backupColVersion,
				"value_path",
				backupColAtMs,
				"source_ip",
				"user_agent",
				"channel",
				"agent_run",
				"agent_session",
				"args_digest",
				"break_glass",
				"delegation_id",
				"secret_stage",
				"tool",
				backupColKind,
				"outcome",
				backupColRequestID,
				"prev_hash",
				"hash",
				"value_count",
				"changes",
				backupColObjectID,
				"fence_version",
				"principal_kind",
				backupColJobID,
				backupColReason,
				"subject_name",
				"subject_namespace",
			},
		},
	}

	return slices.Concat(
		base,
		sqliteWorkspaceBackupTables(),
		sqliteRemoteRunBackupTables(),
		audit,
		sqliteLaterBackupTables(),
	)
}

// sqliteWorkspaceBackupTables lists the column lists of the workspace tables,
// in the order of backup.Tables.
func sqliteWorkspaceBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "workspaces",
			columns: []string{
				"id",
				backupColNamespace,
				backupColName,
				backupColRevision,
				"lock_id",
				"lock_holder",
				"lock_reason",
				"lock_token_id",
				"lock_job_id",
				"locked_at_ms",
				"current_state_version_id",
				"state_generation",
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
				"allow_forced_writes",
				"allow_unlocked_writes",
				backupColDeletedAtMs,
				backupColDeletedName,
				"last_release_lock_id",
				"last_release_holder",
				"last_release_by",
				"last_release_kind",
				"last_release_at_ms",
			},
		},
		{
			table: "state_versions",
			columns: []string{
				"id",
				backupColWorkspaceID,
				backupColStatus,
				"serial",
				"lineage",
				"md5",
				backupColSize,
				"content_key",
				"outputs",
				"force",
				"upload_digest",
				"upload_expires_at_ms",
				"holder",
				"lock_id",
				backupColCreatedAtMs,
				"finalized_at_ms",
				"restored_from",
				"sealed",
				"sensitive_marks",
				"fenced_by",
				"unlocked_write",
				"origin_job",
				"client_encrypted",
				"received_md5",
				"received_size", "parent_version_id", "base_version_id", backupColClaimID,
				"origin_attempt",
			},
		},
	}
}

// sqliteLaterBackupTables lists the column lists of the tables that follow the
// base list in the order of backup.Tables.
func sqliteLaterBackupTables() []sqliteBackupTable {
	return slices.Concat(
		sqliteIdentityBackupTables(),
		sqliteSessionBackupTables(),
		sqliteImportBackupTables(),
		sqliteBlameBackupTables(),
		sqliteRunnerBackupTables(),
		sqliteJobBackupTables(),
		sqliteProfileBackupTables(),
		sqliteManualLockBackupTables(),
		sqlitePreferenceBackupTables(),
		sqliteForgeLinkBackupTables(),
		sqliteFirstAdministratorBackupTables(),
		[]sqliteBackupTable{
			{
				table: backup.TablePreviewExemptions,
				columns: []string{
					"id",
					"namespace_id",
					backupColUnitID,
					"rule_id",
					backupColRevision,
					"class_id",
					backupColPrincipalID,
					backupColCreatorID,
					backupColReason,
					backupColCreatedAtMs,
					"expiry",
					"end_ms",
					backupColRevokedAtMs,
				},
			},
		},
		sqliteLocalUserBackupTables(),
		sqliteMFABackupTables(),
		sqliteSavedViewBackupTables(),
		sqliteDriftBackupTables(),
		sqliteChangeOrderBackupTables(),
		sqliteUnitSettingsBackupTables(),
		sqliteGitHostBackupTables(),
		sqliteRegistryBackupTables(),
		sqliteSinkBackupTables(),
		sqliteTriggerBackupTables(),
		sqliteItemKeyBackupTables(),
		sqliteRedactionBackupTables(),
		sqliteSettingBackupTables(),
		sqlitePlacementBackupTables(),
		sqliteOutputSharingBackupTables(),
		sqliteSelfServiceBackupTables(),
		sqliteQuotaBackupTables(),
		sqliteTrustRuleBackupTables(),
		sqliteClassificationBackupTables(),
		sqliteAgentRecordBackupTables(),
		sqliteUnmanagedBackupTables(),
		sqliteBreakGlassReviewBackupTables(),
		sqliteProxyRuleBackupTables(),
	)
}

// The columns of the tables of the second factors.
const (
	backupColTOTPID    = "totp_id"
	backupColPersonID  = "person_id"
	backupColTOTPCount = "count"
	backupColFailures  = "failures"
	backupColSourceIP  = "source_ip"
	backupColUserAgent = "user_agent"
)

// sqliteTOTPFactorColumns lists every column of mfa_totp_factors, the one
// table of the second factors that a backup carries.
func sqliteTOTPFactorColumns() []string {
	return []string{
		"id", backupColPersonID, backupColSealed, "pending", "pending_until_ms", "last_step", backupColFailures,
		"locked_until_ms", "disabled", "sign_in_failures", "sign_in_locked_until_ms",
	}
}

// sqliteTOTPAttemptColumns lists every column of mfa_totp_attempts, a control
// table: a backup leaves it out and a restore keeps the live rows.
func sqliteTOTPAttemptColumns() []string {
	return []string{
		"id", backupColPersonID, backupColTOTPID, backupColTOTPCount, backupColAtMs, backupColExpiresAtMs,
		"consumed_at_ms",
	}
}

// sqliteMFABackupTables lists the column list of the table of TOTP factors.
func sqliteMFABackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{{table: backup.TableTOTPFactors, columns: sqliteTOTPFactorColumns()}}
}

// sqliteMFAControlTables lists the column list of the table of TOTP attempts.
func sqliteMFAControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{{table: backup.TableTOTPAttempts, columns: sqliteTOTPAttemptColumns()}}
}

// sqliteMFAEmptiedTables lists the column lists of the enrollment codes, the
// pending sign-ins and the recovery codes, which a backup leaves out and a restore empties.
func sqliteMFAEmptiedTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableMFAEnrollmentCodes,
			columns: []string{
				"id",
				backupColPersonID,
				backupColDigest,
				backupColCreatedBy,
				backupColReason,
				backupColCreatedAtMs,
				backupColExpiresAtMs,
			},
		},
		{
			table: backup.TableMFAPendingSignIns,
			columns: []string{
				backupColDigest,
				"id",
				backupColPersonID,
				"method",
				backupColSourceIP,
				backupColUserAgent,
				backupColFailures,
				"enrolls_only",
				backupColCreatedAtMs,
				"first_at_ms",
				backupColExpiresAtMs,
			},
		},
		{table: backup.TableMFARecoveryCodes, columns: []string{backupColPersonID, backupColDigest}},
	}
}

// sqlitePlacementBackupTables lists the column list of the placement rules.
func sqlitePlacementBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "placement_rules",
			columns: []string{
				"id", backupColNamespace, backupColPosition, backupColTool, backupColProject, "stack",
				"collection_id", "created_by", backupColCreatedAtMs,
			},
		},
	}
}

// sqliteOutputSharingBackupTables lists the column list of the sharing rules.
func sqliteOutputSharingBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableOutputSharingRules,
			columns: []string{
				backupColNamespace, "id", "producer_kind", "producer_id", "consumer_kind", "consumer_namespace",
				"consumer_id", "created_by", backupColCreatedAtMs, "shares_each_plain", backupColVersion,
			},
		},
		{
			table:   backup.TableOutputSharingRuleOutputs,
			columns: []string{backupColNamespace, "rule_id", backupColName, "secret"},
		},
	}
}

// sqliteControlTables lists the column list of every table of
// backup.ControlTables: the durable tables and the installation, backups and
// restores tables that a restore keeps. CheckCoverage compares each list with
// the live schema.
func sqliteControlTables() []sqliteBackupTable {
	core := []sqliteBackupTable{
		{
			table:   backup.TableSignInFailures,
			columns: []string{"source", "window_end_ms", "count"},
		},
		{
			table:   backup.TableAuditChainCheck,
			columns: []string{"id", "checked_at_ms", "invalid"},
		},
		{
			table:   backup.TableAuditChainMark,
			columns: []string{"scope", "epoch", "sequence", "marked_at_ms"},
		},
		{
			table: backup.TableBackups,
			columns: []string{
				"id", backupColState, backupColStartedAtMs, backupColEndedAtMs, backupColTarget, "error", colAttempt,
			},
		},
		{
			table: backup.TableRestores,
			columns: []string{
				"id", backupColState, "backup_id", "pre_backup_id", "requested_by", backupColStartedAtMs,
				backupColEndedAtMs, "error", "dev_report", "maintenance_entered", "maintenance_entry",
				"maintenance_leaves", "audit_events", "cleanup_deferrals", "cleanup_wait", "swap_tries",
				"data_unchecked",
			},
		},
		{
			table: backup.TableInstallation,
			columns: []string{
				"id",
				backupColState,
				"kind",
				"housekeeping_installed_at_ms",
				"failover_version_floor",
				"maintenance_entries",
				"maintenance_leaves",
			},
		},
	}

	return slices.Concat(
		sqliteDurableControlTables(), core, sqliteRevocationControlTables(), sqliteAgreementControlTables(),
		sqliteBlobDeleteLeaseControlTables(), sqliteRunnerControlTables(),
		sqliteNameLockControlTables(), sqliteMFAControlTables(),
	)
}

// sqliteDurableControlTables lists the columns of operations, steps and schedules.
func sqliteDurableControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableDurableOperations,
			columns: []string{
				"id",
				"start_key",
				backupColKind,
				"input",
				backupColVersion,
				"state",
				colAttempt,
				"expiries",
				"living_expiries",
				"deadline_releases",
				"failures",
				"last_error",
				"claim_owner",
				backupColClaimToken,
				"claim_expires_at_ms",
				"cancel_requested",
				"cancel_requested_at_ms",
				"not_before_ms",
				"created_at_ms",
				"updated_at_ms",
				"required_labels",
				"avoid_owners",
				"avoid_until_ms",
			},
		},
		{
			table:   backup.TableDurableSteps,
			columns: []string{backupColOperationID, "name", "seq", "result", backupColDoneAtMs},
		},
		{
			table:   backup.TableDurableSchedules,
			columns: []string{"name", "interval_ms", "next_run_at_ms", "last_claimed_at_ms"},
		},
	}
}

// sqliteNameLockControlTables lists the columns of the counts of the lockout
// by name and of the key of their names.
func sqliteNameLockControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableNameLocks,
			columns: []string{
				"scope", backupColName, "sub", "failures", "locked_until_ms", "level", "last_failure_ms",
				"last_lock_end_ms", "reset_after_ms",
			},
		},
		{
			table:   backup.TableNameLockKey,
			columns: []string{"id", "key"},
		},
		{
			table:   backup.TableUsedAssertions,
			columns: []string{"provider_id", "assertion_digest", "until_ms"},
		},
		{
			table:   backup.TableUsedTickets,
			columns: []string{"provider_id", "ticket_digest", "until_ms"},
		},
	}
}

// sqliteRevocationControlTables lists the column list of the control table that
// holds the journal of revocations made in maintenance mode.
func sqliteRevocationControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableMaintenanceRevocations,
			columns: []string{
				"id",
				backupColKind,
				backupColTarget,
				backupColEndReason,
				"actor",
				backupColObject,
				backupColAtMs,
			},
		},
		{
			table:   backup.TableInstanceVersions,
			columns: []string{"id", "binary_version", backupColStartedAtMs},
		},
		{
			table: backup.TableStoreChecks,
			columns: []string{
				"id", backupColTarget, backupColState, "requested_by", backupColStartedAtMs, backupColEndedAtMs,
				backupColError, "report",
			},
		},
	}
}

// sqliteAgreementControlTables lists the columns of the record that each start
// compares its signing key and its admin tokens with.
func sqliteAgreementControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   backup.TableAuditSigningKeys,
			columns: []string{"key_id", backupColPublicKey, backupColRecordedAtMs, "recorded_by"},
		},
		{
			table:   backup.TableBootstrapTokens,
			columns: []string{"id", "position", "verifier", backupColRecordedAtMs, "recorded_by"},
		},
		{
			table:   backup.TableBootstrapTokenHashing,
			columns: []string{"id", "salt", "memory_kib", "iterations", "parallelism"},
		},
	}
}

// sqliteBlobDeleteLeaseControlTables lists the columns of the blob delete
// lease rows. The swap keeps the live rows, so the restore waits for the
// deleters that run now.
func sqliteBlobDeleteLeaseControlTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   backup.TableBlobDeleteLeases,
			columns: []string{backupColHolder, backupColExpiresAtMs},
		},
	}
}

// sqliteSweepTables lists the table of the place of the walk of the job
// artifact sweep and the table of the holds on the content blobs of the
// registry: a backup leaves them out, and a restore empties them.
func sqliteSweepTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   backup.TableJobArtifactSweepCursor,
			columns: []string{"id", "after_job_id", backupColUpdatedAtMs},
		},
		{
			table: backup.TableRegistryBlobHolds,
			columns: []string{
				backupColNamespaceID,
				backupColSHA256,
				backupColHolder,
				backupColPurpose,
				backupColExpiresAtMs,
			},
		},
		{
			table:   backup.TableRegistrySweepCursor,
			columns: []string{"id", "after_key", backupColUpdatedAtMs},
		},
	}
}

// sqliteEmptiedTables lists the column list of every table of
// backup.EmptiedTables and backup.DerivedTables. CheckCoverage compares each list with the live schema.
func sqliteEmptiedTables() []sqliteBackupTable {
	return slices.Concat(
		sqliteEmptiedBaseTables(),
		sqliteUploadAttemptTables(),
		sqliteSweepTables(),
		sqliteSessionKeyTables(),
		sqliteClaimBackupTables(),
		sqliteAgentEmptiedTables(),
		sqliteMFAEmptiedTables(),
		[]sqliteBackupTable{{
			table: backup.TableFollowsDeliveries,
			columns: []string{
				backupColNamespaceID,
				"trigger_id",
				"source_unit_id",
				backupColVersionID,
				"target_unit_id",
				"run_as_id",
				"outcome",
				backupColReason,
				"limit_name",
				"limit_value",
				backupColJobID,
				"started_by",
				"newer_version_id",
				backupColPublishedAtMs,
				backupColEndedAtMs,
				"attempt_count",
				"next_attempt_ms",
				backupColClaimID,
				"outage_since_ms",
				"notified_at_ms",
			},
		}},
		sqliteBreakGlassPassTables(),
		sqliteSourceSnapshotTables(),
	)
}

// sqliteBreakGlassPassTables lists the table of the break-glass passes of
// gates in error: a backup leaves it out, and a restore empties it.
func sqliteBreakGlassPassTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableGateBreakGlassPasses,
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColHolder,
				backupColUnitID,
				"operation_kind",
				"record_id",
				backupColReason,
				"issued_at_ms",
				backupColExpiresAtMs,
				"used_at_ms",
				"used_record_id",
				"final_gates",
				"unanswered_gates",
			},
		},
	}
}

// sqliteSessionKeyTables lists the table of the session key ring: a backup
// leaves it out, and a restore empties it.
func sqliteSessionKeyTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableSessionKeys,
			columns: []string{
				"id", backupColWrapperID, sinkColCiphertext, backupColCreatedAtMs, "seals_from_ms", "seals_until_ms",
				backupColRetiredAtMs,
			},
		},
	}
}

func sqliteUploadAttemptTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "plan_upload_attempts",
			columns: []string{
				"attempt_id",
				backupColNamespaceID,
				backupColWorkspaceID,
				"display_key",
				"apply_key",
				backupColCreatedAtMs,
			},
		},
	}
}

// backupColClaimToken is the column that holds the token of a claim.
const (
	backupColAttemptID  = "attempt_id"
	backupColSessionID  = "session_id"
	backupColStoredSize = "stored_size"
	backupColStoredMD5  = "stored_md5"
	backupColStep       = "step"
)

const backupColClaimToken = "claim_token"

// sqliteDurableExpiries is the emptied table of the counted expiries.
func sqliteDurableExpiries() sqliteBackupTable {
	return sqliteBackupTable{
		table:   backup.TableDurableExpiries,
		columns: []string{"operation_id", backupColClaimToken, backupColOwner, "expired_at_ms"},
	}
}

// sqliteDurableHeartbeats is the emptied table of the heartbeats.
func sqliteDurableHeartbeats() sqliteBackupTable {
	return sqliteBackupTable{
		table:   backup.TableDurableHeartbeats,
		columns: []string{backupColOwner, backupColAtMs, "lease_ms"},
	}
}

// sqliteEmptiedBaseTables lists the emptied tables that are not claim tables.
func sqliteEmptiedBaseTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   backup.TableIdempotencyRecords,
			columns: sqliteIdempotencyRecordColumns(),
		},
		{
			table:   backup.TableIdempotencyServerKey,
			columns: []string{"id", "wrapped_key", backupColWrapperID},
		},
		sqliteDurableExpiries(),
		sqliteDurableHeartbeats(),
		{
			table:   backup.TableGitHostEventReceiptCount,
			columns: []string{"id", "receipts", "max_receipts"},
		},
		{
			table: backup.TableGitHostEventReceipts,
			columns: []string{
				"kind", "delivery_id", "body_digest", backupColInstallationID, "event_kind", "repo", "review_id",
				"received_at_ms",
			},
		},
		{
			table:   backup.TableLocalUserResets,
			columns: sqliteLocalUserResetColumns(),
		},
		{
			table:   backup.TablePasskeyChallenges,
			columns: sqlitePasskeyChallengeColumns(),
		},
		{
			table:   backup.TableFirstAdministratorCodes,
			columns: sqliteFirstAdministratorCodeColumns(),
		},
		{
			table: backup.TableJobTokens,
			columns: []string{
				backupColDigest, backupColNamespaceID, "starter_id", backupColJobID, backupColUnitTool,
				backupColUnitID, "claim_operation", backupColClaimToken, backupColExpiresAtMs,
				backupColCreatedAtMs,
			},
		},
		{
			table: backup.TableProfileOpenSessions,
			columns: []string{
				backupColNamespaceID,
				"id",
				"root_profile_id",
				backupColOwnerKind,
				backupColOwnerID,
				"consumer",
				"paths",
				backupColSealed,
				backupColCreatedAtMs,
				backupColExpiresAtMs,
			},
		},
		{
			table: backup.TableUnitState,
			columns: []string{
				backupColUnitID, backupColNamespaceID, "version_id", "restored_version_id", "final_version_id",
				"final_commit", "final_job", "final_at_ms",
			},
		},
	}
}

// sqliteAgentEmptiedTables lists the columns of the probes and pending model
// connection documents. A backup leaves them out.
func sqliteAgentEmptiedTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table:   "agent_connection_pending",
			columns: []string{backupColProbeID, sqliteProxyColDocument, backupColVersion, backupColCreatedAtMs},
		},
		{
			table:   "agent_probes",
			columns: []string{backupColProbeID, backupColStartedAtMs, "document_hash", backupColState},
		},
	}
}

// sqliteClaimBackupTables lists the column lists of the tables of the apply
// claims. A backup leaves them out.
func sqliteClaimBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableWorkspaceClaimTouches,
			columns: []string{
				backupColWorkspaceID,
				backupColSeq,
				"version_id",
				"addresses",
				"finalized_at_ms",
				"all_addresses",
			},
		},
		{
			table: backup.TableWorkspaceClaimWaits,
			columns: []string{
				backupColWorkspaceID, backupColSeq, "namespace_id", "job_id", backupColClaimID, "plan_id",
				"holder_id", sinkColPrincipal, "trigger_name", "strict_case", "holder_case", "successor_id",
			},
		},
		{
			table: backup.TableWorkspaceClaims,
			columns: []string{
				"id",
				backupColWorkspaceID,
				backupColSeq,
				"base",
				"addresses",
				sinkColPrincipal,
				"job_id",
				"trigger_name",
				backupColState,
				backupColStartedAtMs,
				backupColEndedAtMs,
				"lease_ends_at_ms",
				"renewed_at_ms",
				"blocker_id",
				"overlap_address",
				"last_client_serial",
				"strict_case",
				"refusal_case",
				"plan_id",
				"no_state",
			},
		},
	}
}

// sqliteSessionBackupTables lists the column lists of the session tables.
func sqliteSessionBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "sessions",
			columns: []string{
				"id",
				backupColPrincipalID,
				backupColDigest,
				"provider",
				backupColCreatedAtMs,
				"last_seen_at_ms",
				"auth_time_ms",
				backupColEndedAtMs,
				backupColEndReason,
				"sign_in_reason",
				"source_ip",
				"user_agent",
				"generation",
			},
		},
		{
			table:   "oidc_providers",
			columns: []string{backupColProviderID, backupColIssuer, backupColCreatedAtMs},
		},
		{
			table:   "installation_secret_keys",
			columns: []string{backupColScopeID, backupColWrapperID, "ciphertext", backupColCreatedAtMs},
		},
		sqliteProviderBackupTable(),
	}
}

// sqliteProviderBackupTable returns the column list of the stored sign-in
// providers.
func sqliteProviderBackupTable() sqliteBackupTable {
	return sqliteBackupTable{
		table: "sign_in_providers",
		columns: []string{
			backupColProviderID,
			"issuer",
			backupColDisplayName,
			"client_id",
			"client_secret",
			"scopes",
			"auto_create",
			backupColEnabled,
			backupColCreatedAtMs,
			"updated_at_ms",
			"version",
			"mode",
			"authorization_url",
			"token_url",
			"userinfo_url",
			"name_claim",
			"username_claim",
			"email_claim",
			"cas_server_url",
			"cas_subject_attribute",
			"header_preset",
			"header_name",
			"header_issuer",
			"header_audience",
			"header_key_url",
			"header_signer_arn",
			"header_client_id",
			"header_trusted_proxies",
			"directory_url",
			"directory_settings",
		},
	}
}

// sqliteIdentityBackupTables lists the column lists of the identity tables
// (ADR 52, ADR 53): principals, groups, memberships, access tokens, roles,
// grants, the audit sink cursors and the token policy, in the order of
// backup.Tables.
//
//nolint:funlen // A constant table of column names; its length is the schema.
func sqliteIdentityBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "principals",
			columns: []string{
				"id",
				backupColSubject,
				backupColDisplayName,
				backupColKind,
				backupColSource,
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
				backupColDeletedAtMs,
				"disabled_at_ms",
				"last_active_at_ms",
				"last_sign_in_at_ms",
				backupColNamespaceID,
				"break_glass",
				backupColName,
			},
		},
		{
			table: "principal_groups",
			columns: []string{
				"id",
				backupColName,
				backupColNameKey,
				"description",
				backupColSource,
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
				backupColDeletedAtMs,
				"closed_to_identity_provider",
				"trusted_by",
				"trusted_at_ms",
			},
		},
		{
			table: "group_members",
			columns: []string{
				backupColGroupID,
				backupColPrincipalID,
				backupColAddedAtMs,
				"removed_at_ms",
				backupColSource,
				backupColSourceID,
				backupColState,
				"suspended_at_ms",
				"pinned",
			},
		},
		{
			table: "group_mappings",
			columns: []string{
				backupColSource,
				backupColSourceID,
				"claim_value",
				backupColGroupID,
				backupColCreatedBy,
				backupColCreatedAtMs,
			},
		},
		{
			table: "member_removal_alerts",
			columns: []string{
				backupColSourceKind,
				backupColSourceID,
				"alerted_at_ms",
			},
		},
		{
			table: "member_removals",
			columns: []string{
				"id",
				backupColSourceKind,
				backupColSourceID,
				backupColGroupID,
				"removed",
				"members_before",
				backupColAtMs,
			},
		},
		{
			table: "temp_admins",
			columns: []string{
				backupColPrincipalID,
				backupColSubject,
				backupColExpiresAtMs,
				backupColCreatedAtMs,
				backupColCreatedBy,
				backupColReason,
				backupColEndedAtMs,
				"review_opened_at_ms",
			},
		},
		{
			table: "access_tokens",
			columns: []string{
				"id",
				"ip_allowlist",
				backupColPrincipalID,
				backupColName,
				backupColKind,
				backupColDigest,
				backupColCreatedAtMs,
				backupColExpiresAtMs,
				"last_used_at_ms",
				backupColRevokedAtMs,
				"replaced_by",
				backupColCreatedBy,
				"maker_id",
				"disabled_at_ms",
			},
		},
		{
			table: "roles",
			columns: []string{
				"id",
				backupColName,
				backupColNameKey,
				"description",
				"actions",
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
				backupColDeletedAtMs,
			},
		},
		{
			table: "grants",
			columns: []string{
				"id",
				backupColSubject,
				"subject_kind",
				"subject_id",
				"role",
				backupColObject,
				"target",
				"object_kind",
				backupColNamespace,
				"condition",
				backupColCreatedAtMs,
				backupColCreatedBy,
				backupColRevokedAtMs,
				"revoked_by",
				backupColExpiresAtMs,
			},
		},
		{
			table: "audit_sink_cursors",
			columns: []string{
				"sink",
				backupColNamespace,
				backupColSequence,
				backupColUpdatedAtMs,
			},
		},
		{
			table: "audit_sink_leases",
			columns: []string{
				"sink",
				"holder",
				backupColExpiresAtMs,
			},
		},
		{
			table: "access_token_policy",
			columns: []string{
				"id",
				"max_lifetime_ms",
				"inactivity_ms",
				"disable_tokens",
				"disable_accounts",
				"disable_break_glass",
				backupColUpdatedAtMs,
				"exchange_lifetime_ms",
			},
		},
		{
			table:   "session_policy",
			columns: []string{"id", "idle_ms", "max_length_ms", backupColUpdatedAtMs, "token_freshness_ms"},
		},
		{
			table: "agent_probe_usage",
			columns: []string{
				backupColProbeID, "check_name", colAttempt, "origin", "model", "provider_request_id",
				"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", backupColRecordedAtMs,
			},
		},
		{
			table:   "agent_hmac_key",
			columns: []string{sinkColRef, sinkColCiphertext},
		},
		{
			table: "agent_secret_items",
			columns: []string{
				sinkColRef,
				backupColName,
				sinkColCiphertext,
				backupColCreatedAtMs,
				"changed_at_ms",
				agentColLastUsedAtMs,
			},
		},
		{
			table: "agent_connection_current",
			columns: []string{
				sinkColRef, sqliteProxyColDocument, backupColVersion, backupColCreatedAtMs, "changed_at_ms",
			},
		},
		{
			table:   "agent_secret_refs",
			columns: []string{sinkColRef, "secret"},
		},
		{
			table:   "agent_egress_allowlist",
			columns: []string{"id", backupColUpdatedAtMs},
		},
		{
			table:   "agent_egress_allowlist_hosts",
			columns: []string{"id", "host"},
		},
		{
			table:   "agent_egress_allowlist_rules",
			columns: []string{"id", "cidr", "port", "http"},
		},
	}
}

const backupColCreatorID = "creator_id"

// sqliteRemoteRunBackupTables lists the columns of the tables of the remote runs and their
// configuration versions, in the order of backup.Tables.
func sqliteRemoteRunBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "configuration_versions",
			columns: []string{
				"id", backupColWorkspaceID, backupColCreatedBy, backupColCreatedAtMs, "speculative", backupColState,
				"upload_digest", "upload_expires_at_ms", "uploaded_at_ms", "body_mac", "file_set",
				backupColReason,
			},
		},
		{
			table: "remote_runs",
			columns: []string{
				"id", backupColWorkspaceID, "configuration_version_id", backupColCreatedBy, backupColCreatedAtMs,
				"message", "end_state", backupColReason, backupColEndedAtMs,
			},
		},
		{
			table: "file_sets",
			columns: []string{
				backupColNamespaceID,
				backupColTool,
				backupColUnitID,
				"item",
				"manifest",
				"tar_size",
				"item_key_id",
				backupColCreatedBy,
				backupColCreatedAtMs,
				"tar_blob",
				backupColStoredSize,
				backupColStoredMD5,
				"redacted_at_ms",
			},
		},
	}
}

func sqliteIdempotencyRecordColumns() []string {
	return []string{
		sinkColPrincipal,
		"method",
		"path",
		"idem_key",
		"fingerprint",
		"token",
		"status",
		"headers",
		backupColBody,
		backupColCreatedAtMs,
	}
}
