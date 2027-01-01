package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/blobrefs"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/migrate"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	_ backup.Registry  = (*Store)(nil)
	_ backup.Inspector = (*Store)(nil)
	_ backup.KeyPeeker = (*Store)(nil)
)

// pgMD5Len is the length of an MD5 checksum in bytes.
const pgMD5Len = 16

// COPY column names shared by several backup tables.
const (
	pgColEndReason    = "end_reason"
	pgColArrival      = "arrival"
	pgColUnitID       = "unit_id"
	pgColItem         = "item"
	pgColUnitTool     = "unit_tool"
	pgColRequestID    = "request_id"
	pgColSecret       = "secret"
	pgColNameKey      = "name_key"
	pgColCreatedAtMs  = "created_at_ms"
	pgColKeyID        = "key_id"
	pgColPublicKey    = "public_key"
	pgColRecordedAtMs = "recorded_at_ms"
	pgColCreatedBy    = "created_by"
	pgColGroupID      = "group_id"
	pgColSourceID     = "source_id"
	pgColSourceKind   = "source_kind"
	pgColDigest       = "digest"
	pgColEndedAtMs    = "ended_at_ms"
	pgColError        = "error"
	pgColName         = "name"
	pgColDescription  = "description"
	pgColKey          = "key"
	pgColIssuer       = "issuer"
	pgColNamespace    = "namespace"
	pgColNamespaceID  = "namespace_id"
	pgColReason       = "reason"
	pgColClaimID      = "claim_id"
	pgColSeq          = "seq"
	pgColBlobKey      = "blob_key"
	pgColSequence     = "sequence"
	pgColSize         = "size"
	pgColStackID      = "stack_id"
	pgColWrapperID    = "wrapper_id"
	pgColRetiredAtMs  = "retired_at_ms"
	pgColScopeID      = "scope_id"
	pgColStartedAtMs  = "started_at_ms"
	pgColState        = "state"
	pgColStatus       = "status"
	pgColUpdateID     = "update_id"
	pgColVersion      = "version"
	pgColUpdatedBy    = "updated_by"
	pgColBundleID     = "bundle_id"
	pgColUpdatedAtMs  = "updated_at_ms"
	pgColDeletedAtMs  = "deleted_at_ms"
	pgColSource       = "source"
	pgColKind         = "kind"
	pgColUsedAtMs     = "used_at_ms"
	pgColTarget       = "target"
	pgColObject       = "object"
	pgColSubject      = "subject"
	pgColDeletedName  = "deleted_name"
	pgColTool         = "tool"
	pgColPosition     = "position"
	pgColProject      = "project"
	pgColJobID        = "job_id"
	pgColObjectKind   = "object_kind"
	pgColObjectID     = "object_id"
	pgColResourceKey  = "resource_key"
	pgColPrincipalID  = "principal_id"
	pgColAttempt      = "attempt"
	pgColProbeID      = "probe_id"
	pgColDisplayName  = "display_name"
	pgColProviderID   = "provider_id"
	pgColSink         = "sink"
	pgColExpiresAtMs  = "expires_at_ms"
	pgColOwnerID      = "owner_id"
	pgColOwnerKind    = "owner_kind"
	pgColSealed       = "sealed"
	pgColPoolID       = "pool_id"
	pgColEnabled      = "enabled"

	pgColPublishedAtMs = "published_at_ms"
	pgColVersionID     = "version_id"
	pgColAttempts      = "attempts"
	pgColDoneAtMs      = "done_at_ms"
	pgColPurgedAtMs    = "purged_at_ms"
)

// pgQuerier is the QueryRow of a pool or a transaction, for the hand-written
// backup queries whose table names come from the allowlist backup.Tables.
type pgQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// pgCopyTable describes the COPY columns of one backup table: the columns to
// dump in order, and the key prefix that orders the dump deterministically.
type pgCopyTable struct {
	columns []string
	orderBy []string
	table   string
}

// pgCopyTables lists the COPY columns of every table of backup.Tables, in
// foreign-key order: namespaces first, state_versions after workspaces.
// Coverage and load order come from backup.Tables alone; this holds only
// column metadata. pgCopySpec reports an error for a table missing here, so a
// new table in backup.Tables breaks loudly until its columns land here.
func pgCopyTables() []pgCopyTable {
	tables := append([]pgCopyTable{}, pgCopyStackTables()...)
	tables = append(tables, pgCopyUpdateTables()...)
	tables = append(tables, pgCopyScopeTables()...)
	tables = append(tables, pgCopyCollectionTables()...)
	tables = append(tables, pgCopyOutputSharingTables()...)
	tables = append(tables, pgCopyGateTables()...)
	tables = append(tables, pgInventoryChangeTables()...)
	tables = append(tables, pgCopyWorkspaceTables()...)
	tables = append(tables, pgCopyRemoteRunTables()...)
	tables = append(tables, pgCopyIdentityTables()...)
	tables = append(tables, pgCopySessionTables()...)
	tables = append(tables, pgCopyImportTables()...)
	tables = append(tables, pgCopyBlameTables()...)
	tables = append(tables, pgCopyRunnerTables()...)
	tables = append(tables, pgCopyJobTables()...)
	tables = append(tables, pgCopyProfileTables()...)
	tables = append(tables, pgCopyManualLockTables()...)
	tables = append(tables, pgCopyPreferenceTables()...)
	tables = append(tables, pgCopyForgeLinkTables()...)
	tables = append(tables, pgCopyFirstAdministratorTables()...)
	tables = append(
		tables,
		pgCopyTable{
			table: backup.TablePreviewExemptions,
			columns: []string{
				"id",
				pgColNamespaceID,
				pgColUnitID,
				pgColRuleID,
				pgColRevision,
				"class_id",
				pgColPrincipalID,
				pgColCreatorID,
				pgColReason,
				pgColCreatedAtMs,
				"expiry",
				"end_ms",
				pgColRevokedAtMs,
			},
			orderBy: []string{"id"},
		},
	)
	tables = append(tables, pgCopyLocalUserTables()...)
	tables = append(tables, pgCopyMFATables()...)
	tables = append(tables, pgCopySavedViewTables()...)
	tables = append(tables, pgCopyDriftTables()...)
	tables = append(tables, pgCopyChangeOrderTables()...)
	tables = append(tables, pgCopyUnitSettingsTables()...)
	tables = append(tables, pgCopyGitHostTables()...)
	tables = append(tables, pgCopyRegistryTables()...)
	tables = append(tables, pgCopySinkTables()...)
	tables = append(tables, pgCopyTriggerTables()...)
	tables = append(tables, pgCopyItemKeyTables()...)
	tables = append(tables, pgCopyRedactionTables()...)
	tables = append(tables, pgCopySettingTables()...)
	tables = append(tables, pgCopySelfServiceTables()...)
	tables = append(tables, pgCopyQuotaTables()...)
	tables = append(tables, pgCopyTrustRuleTables()...)
	tables = append(tables, pgCopyClassificationTables()...)
	tables = append(tables, pgCopyAgentRecordTables()...)
	tables = append(tables, pgCopyBreakGlassReviewTables()...)
	tables = append(tables, pgCopyUnmanagedTables()...)
	tables = append(tables, pgCopyProxyRuleTables()...)

	return tables
}

// pgCopyStackTables holds the COPY columns of the namespace and stack
// tables, in foreign-key order.
func pgCopyStackTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "namespaces",
			columns: []string{
				pgColName, "primary_installation", "failover_version", pgColCreatedAtMs,
				"allow_forced_writes", "allow_unlocked_writes", "id", "output_sharing_default",
				"source_filter",
			},
			orderBy: []string{pgColName},
		},
		{
			table: "stacks",
			columns: []string{
				pgColNamespace, pgColProject, pgColName, "id", pgColVersion, pgColCreatedAtMs, pgColUpdatedAtMs,
				pgColDeletedAtMs, pgColDeletedName,
			},
			orderBy: []string{pgColNamespace, pgColProject, pgColName},
		},
		{
			table:   "stack_tags",
			columns: []string{pgColStackID, pgColName, "value"},
			orderBy: []string{pgColStackID, pgColName},
		},
		{
			table: "updates",
			columns: []string{
				pgColStackID,
				"id",
				pgColKind,
				"dry_run",
				pgColStatus,
				pgColVersion,
				pgColRevision,
				"lease_digest",
				"lease_expires_at_ms",
				pgColCreatedAtMs,
				pgColStartedAtMs,
				pgColEndedAtMs,
				pgColCreatedBy,
				"created_by_principal_id",
				"restored_from",
				"journal_version",
				"journal_closed",
				"token_id",
				"journal_records_changed",
				pgColJobID,
				"job_operation",
				"job_claim",
				"job_fence",
				"git_head",
				"cli_version",
				"gate_basis",
				pgColEndReason,
			},
			orderBy: []string{pgColStackID, "id"},
		},
	}
}

// pgCopyUpdateTables holds the COPY columns of the update, checkpoint and
// journal tables, in foreign-key order.
func pgCopyUpdateTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "checkpoints",
			columns: []string{
				pgColStackID, pgColUpdateID, "lease_digest", "schema_version", pgColSequence,
				pgColDigest, "invalid", "features", "saved_at_ms",
				pgColBlobKey, pgColSize, "blob_size", "blob_md5",
			},
			orderBy: []string{pgColStackID, pgColUpdateID},
		},
		{
			table: "checkpoint_supersedes",
			columns: []string{
				pgColBlobKey, pgColStackID, pgColUpdateID, pgColSize, "superseded_at_ms",
			},
			orderBy: []string{pgColStackID, pgColBlobKey},
		},
		{
			table:   "update_events",
			columns: []string{pgColStackID, pgColUpdateID, pgColSequence, "timestamp_ms", "payload"},
			orderBy: []string{pgColStackID, pgColUpdateID, pgColSequence},
		},
		{
			table: "update_journal",
			columns: []string{
				pgColStackID, pgColUpdateID, pgColArrival, pgColBlobKey, pgColSHA256, "md5", pgColSize,
				"lowest_sequence", "sequence_ids", "operation_ids",
			},
			orderBy: []string{pgColStackID, pgColUpdateID, pgColArrival},
		},
		{
			table:   "update_journal_sequences",
			columns: []string{pgColStackID, pgColUpdateID, pgColSequence, pgColArrival, pgColSHA256},
			orderBy: []string{pgColStackID, pgColUpdateID, pgColSequence},
		},
		{
			table: "update_journal_refusals",
			columns: []string{
				pgColStackID, pgColUpdateID, pgColArrival, "sequence_ids", "status", pgColReason,
			},
			orderBy: []string{pgColStackID, pgColUpdateID, pgColArrival},
		},
	}
}

// pgInventoryChangeTables holds the COPY columns of the inventory change log.
func pgInventoryChangeTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   "inventory_change_heads",
			columns: []string{pgColNamespaceID, "last_seq"},
			orderBy: []string{pgColNamespaceID},
		},
		{
			table: "inventory_changes",
			columns: []string{
				pgColNamespaceID, pgColSeq, pgColAtMs, pgColTool, pgColUnitID, pgColName, pgColDisplayName,
				pgColStatus, "collection", pgColKind, pgColResourceCount,
			},
			orderBy: []string{pgColNamespaceID, pgColSeq},
		},
	}
}

// pgCopyScopeTables holds the COPY columns of the secret and inventory
// tables, in foreign-key order.
func pgCopyScopeTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "secret_keys",
			columns: []string{
				pgColNamespace, pgColStackID, pgColWrapperID, "ciphertext", pgColCreatedAtMs,
			},
			orderBy: []string{pgColNamespace, pgColStackID},
		},
		{
			table: "inventory",
			columns: []string{
				pgColNamespace, pgColTool, pgColName, pgColUnitID, pgColDisplayName,
				"last_changed_ms", pgColStatus, "resource_count",
				"lock_holder", "lock_since_ms", "lock_operation",
				"last_release_lock_id", "last_release_holder", "last_release_by", "last_release_kind",
				"last_release_at_ms",
			},
			orderBy: []string{pgColNamespace, pgColTool, pgColName},
		},
		{
			table:   "inventory_labels",
			columns: []string{pgColNamespace, pgColUnitID, pgColLabelKey, "label_value"},
			orderBy: []string{pgColUnitID, pgColLabelKey},
		},
		{
			table:   "inventory_deleted",
			columns: []string{pgColNamespace, pgColTool, pgColUnitID, pgColName, pgColDeletedAtMs, "purge_after_ms"},
			orderBy: []string{pgColTool, pgColUnitID},
		},
	}
}

// pgCopyOutputSharingTables holds the COPY columns of the sharing rules.
func pgCopyOutputSharingTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableOutputSharingRules,
			columns: []string{
				pgColNamespace, "id", "producer_kind", "producer_id", "consumer_kind", "consumer_namespace",
				"consumer_id", "created_by", pgColCreatedAtMs, "shares_each_plain", pgColVersion,
			},
			orderBy: []string{pgColNamespace, "id"},
		},
		{
			table:   backup.TableOutputSharingRuleOutputs,
			columns: []string{pgColNamespace, "rule_id", pgColName, pgColSecret},
			orderBy: []string{pgColNamespace, "rule_id", pgColName},
		},
	}
}

// pgCopyCollectionTables holds the COPY columns of the collection, context and
// blob purge tables, in foreign-key order.
func pgCopyCollectionTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "collections",
			columns: []string{
				"id", pgColNamespace, pgColNameKey, pgColName, pgColCreatedAtMs,
			},
			orderBy: []string{pgColNamespace, pgColNameKey},
		},
		{
			table: "collection_members",
			columns: []string{
				pgColUnitID, pgColNamespace, "collection_key", "assigned_at_ms",
			},
			orderBy: []string{pgColUnitID},
		},
		{
			table: "placement_rules",
			columns: []string{
				"id", pgColNamespace, pgColPosition, pgColTool, pgColProject, "stack", pgColCollectionID,
				"created_by", pgColCreatedAtMs,
			},
			orderBy: []string{pgColNamespace, pgColPosition, "id"},
		},
		{
			table: "object_context",
			columns: []string{
				pgColNamespaceID,
				pgColObjectKind,
				pgColObjectID,
				pgColTool,
				pgColResourceKey,
				pgColSource,
				"fields",
				"warning",
				"item_id",
				"item_seq",
				"resource_deleted_at_ms",
				"marks_seq",
				"updated_at_ms",
				pgColUpdatedBy,
			},
			orderBy: []string{pgColNamespaceID, pgColObjectKind, pgColObjectID, pgColResourceKey, pgColSource},
		},
		{
			table: "object_context_owners",
			columns: []string{
				pgColNamespaceID, pgColOwner, pgColObjectKind, pgColObjectID, pgColResourceKey, pgColSource,
			},
			orderBy: []string{
				pgColNamespaceID,
				pgColOwner,
				pgColObjectKind,
				pgColObjectID,
				pgColResourceKey,
				pgColSource,
			},
		},
		{
			table:   "blob_purges",
			columns: []string{pgColTool, pgColUnitID, pgColNamespaceID, pgColPurgedAtMs},
			orderBy: []string{pgColTool, pgColUnitID},
		},
	}
}

// pgCopyWorkspaceTables holds the COPY columns of the workspace tables, in
// foreign-key order.
func pgCopyWorkspaceTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "workspaces",
			columns: []string{
				"id",
				pgColNamespace,
				pgColName,
				pgColRevision,
				"lock_id",
				"lock_holder",
				"lock_reason",
				"lock_token_id",
				"lock_job_id",
				"locked_at_ms",
				"current_state_version_id",
				"state_generation",
				pgColCreatedAtMs,
				pgColUpdatedAtMs,
				"allow_forced_writes",
				"allow_unlocked_writes",
				pgColDeletedAtMs,
				pgColDeletedName,
				"last_release_lock_id",
				"last_release_holder",
				"last_release_by",
				"last_release_kind",
				"last_release_at_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table: "state_versions",
			columns: []string{
				"id", pgColWorkspaceID, pgColStatus, "serial", "lineage", "md5", pgColSize,
				"content_key", "outputs", "force", "upload_digest", "upload_expires_at_ms",
				"holder", "lock_id", pgColCreatedAtMs, "finalized_at_ms", "restored_from", "sealed",
				"sensitive_marks", "fenced_by", "unlocked_write", "origin_job", "client_encrypted",
				"received_md5", "received_size", "parent_version_id", "base_version_id", pgColClaimID,
				"origin_attempt",
			},
			orderBy: []string{"id"},
		},
		{
			table: "audit_entries",
			columns: []string{
				pgColNamespace, pgColSequence, pgColSubject, "idp_subject", "token_id", "action",
				pgColObject, pgColVersion, "value_path", pgColAtMs, "source_ip", "user_agent",
				"channel", "agent_run", "agent_session", "args_digest", "break_glass", "delegation_id",
				"secret_stage", "tool", pgColKind, "outcome", pgColRequestID, "prev_hash", "hash", "value_count",
				"changes", pgColObjectID, "fence_version", "principal_kind", pgColJobID, pgColReason,
				"subject_name", "subject_namespace",
			},
			orderBy: []string{pgColNamespace, pgColSequence},
		},
		{
			table:   "audit_sink_cursors",
			columns: []string{pgColSink, pgColNamespace, pgColSequence, pgColUpdatedAtMs},
			orderBy: []string{pgColSink, pgColNamespace},
		},
		{
			table:   "audit_sink_leases",
			columns: []string{pgColSink, "holder", pgColExpiresAtMs},
			orderBy: []string{pgColSink},
		},
	}
}

// pgTOTPFactorColumns holds the columns of the table of TOTP factors, the one
// table of the second factors that a backup carries.
func pgTOTPFactorColumns() []string {
	return []string{
		"id", pgColPersonID, pgColSealed, "pending", "pending_until_ms", "last_step", pgColFailures, "locked_until_ms",
		"disabled", "sign_in_failures", "sign_in_locked_until_ms",
	}
}

// pgCopyMFATables holds the COPY columns of the table of TOTP factors, in the
// order of backup.Tables.
func pgCopyMFATables() []pgCopyTable {
	return []pgCopyTable{
		{table: backup.TableTOTPFactors, columns: pgTOTPFactorColumns(), orderBy: []string{"id"}},
	}
}

// pgRestoreColumns lists the columns of restores, for the copy of the
// control tables.
func pgRestoreColumns() []string {
	return []string{
		"id", pgColState, "backup_id", "pre_backup_id", "requested_by",
		pgColStartedAtMs, pgColEndedAtMs, "error", "dev_report", "maintenance_entered",
		"maintenance_entry", "maintenance_leaves", "audit_events",
		"cleanup_deferrals", "cleanup_wait", "swap_tries", "data_unchecked",
	}
}

// pgControlTables lists the column list of every table of
// backup.ControlTables: the durable tables live in the live schema, the
// installation, backups and restores tables in the control schema. CheckCoverage
// compares each list with the live columns, so a migration that adds a column
// fails until its author adds the column here.
func pgControlTables() []pgCopyTable {
	return slices.Concat(
		pgCoreControlTables(), pgStoreCheckControlTables(), pgBlobDeleteLeaseControlTables(), pgRunnerControlTables(),
		pgNameLockControlTables(), pgMFAControlTables(), pgAgreementControlTables(),
	)
}

// pgCoreControlTables holds the COPY columns of the durable tables and the
// installation, backups and restores tables.
func pgCoreControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableDurableOperations,
			columns: []string{
				"id", "start_key", "kind", "input", pgColVersion, "state", pgColAttempt, "expiries",
				"living_expiries", "deadline_releases", "failures", "last_error", "claim_owner", pgColClaimToken,
				"claim_expires_at_ms", "cancel_requested",
				"cancel_requested_at_ms", "not_before_ms", "created_at_ms", "updated_at_ms", "required_labels",
				"avoid_owners", "avoid_until_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableDurableSteps,
			columns: []string{pgColOperationID, pgColName, pgColSeq, "result", pgColDoneAtMs},
			orderBy: []string{pgColOperationID, pgColSeq},
		},
		{
			table:   backup.TableDurableSchedules,
			columns: []string{pgColName, "interval_ms", "next_run_at_ms", "last_claimed_at_ms"},
			orderBy: []string{pgColName},
		},
		{
			table:   backup.TableSignInFailures,
			columns: []string{"source", "window_end_ms", "count"},
			orderBy: []string{"source", "window_end_ms"},
		},
		{
			table:   backup.TableAuditChainCheck,
			columns: []string{"id", "checked_at_ms", "invalid"},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableAuditChainMark,
			columns: []string{"scope", "epoch", "sequence", "marked_at_ms"},
			orderBy: []string{"scope"},
		},
		{
			table:   backup.TableBackups,
			columns: []string{"id", pgColState, pgColStartedAtMs, pgColEndedAtMs, pgColTarget, "error", pgColAttempt},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableRestores,
			columns: pgRestoreColumns(),
			orderBy: []string{pgColStartedAtMs, "id"},
		},
		{
			table: backup.TableInstallation,
			columns: []string{
				"id", pgColState, "kind", "housekeeping_installed_at_ms", "failover_version_floor",
				"maintenance_entries", "maintenance_leaves",
			},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableMaintenanceRevocations,
			columns: []string{"id", pgColKind, pgColTarget, pgColEndReason, "actor", pgColObject, pgColAtMs},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableInstanceVersions,
			columns: []string{"id", "binary_version", pgColStartedAtMs},
			orderBy: []string{"id"},
		},
	}
}

// pgAgreementControlTables holds the COPY columns of the record that each
// start compares its signing key and its admin tokens with.
func pgAgreementControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   backup.TableAuditSigningKeys,
			columns: []string{pgColKeyID, pgColPublicKey, pgColRecordedAtMs, "recorded_by"},
			orderBy: []string{pgColKeyID},
		},
		{
			table:   backup.TableBootstrapTokens,
			columns: []string{"id", "position", "verifier", pgColRecordedAtMs, "recorded_by"},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableBootstrapTokenHashing,
			columns: []string{"id", "salt", "memory_kib", "iterations", "parallelism"},
			orderBy: []string{"id"},
		},
	}
}

// pgNameLockControlTables holds the COPY columns of the counts of the
// lockout by name and of the key of their names.
func pgNameLockControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableNameLocks,
			columns: []string{
				sinkColScope, pgColName, "sub", "failures", "locked_until_ms", "level", "last_failure_ms",
				"last_lock_end_ms", "reset_after_ms",
			},
			orderBy: []string{sinkColScope, pgColName, "sub"},
		},
		{
			table:   backup.TableNameLockKey,
			columns: []string{"id", pgColKey},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableUsedAssertions,
			columns: []string{pgColProviderID, "assertion_digest", "until_ms"},
			orderBy: []string{pgColProviderID, "assertion_digest"},
		},
		{
			table:   backup.TableUsedTickets,
			columns: []string{pgColProviderID, "ticket_digest", "until_ms"},
			orderBy: []string{pgColProviderID, "ticket_digest"},
		},
	}
}

// pgStoreCheckControlTables lists the column list of the store check rows,
// which live in the control schema.
func pgStoreCheckControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableStoreChecks,
			columns: []string{
				"id", pgColTarget, pgColState, "requested_by", pgColStartedAtMs, pgColEndedAtMs, pgColError, "report",
			},
			orderBy: []string{"id"},
		},
	}
}

// pgBlobDeleteLeaseControlTables lists the column list of the blob delete
// lease rows, which live in the live schema. The swap keeps the live rows, so
// the restore waits for the deleters that run now.
func pgBlobDeleteLeaseControlTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   backup.TableBlobDeleteLeases,
			columns: []string{pgColHolder, pgColExpiresAtMs},
			orderBy: []string{pgColHolder},
		},
	}
}

// pgProfileOpenSessionColumns lists the columns of the table of open
// sessions.
func pgProfileOpenSessionColumns() []string {
	return []string{
		pgColNamespaceID, "id", "root_profile_id", pgColOwnerKind, pgColOwnerID, "consumer", "paths", pgColSealed,
		pgColCreatedAtMs, pgColExpiresAtMs,
	}
}

// pgEmptiedTables lists the column list of every table of
// backup.EmptiedTables and backup.DerivedTables. CheckCoverage compares each list with the live
// columns.
func pgEmptiedTables() []pgCopyTable {
	return slices.Concat(
		pgEmptiedBaseTables(),
		pgUploadAttemptTables(),
		pgSweepTables(),
		pgSessionKeyTables(),
		pgEmptiedAgentTables(),
		pgCopyClaimTables(),
		pgMFAEmptiedTables(),
		[]pgCopyTable{{
			table: backup.TableFollowsDeliveries,
			columns: []string{
				pgColNamespaceID, "trigger_id", "source_unit_id", pgColVersionID, "target_unit_id", "run_as_id",
				"outcome", pgColReason, "limit_name", "limit_value", pgColJobID, "started_by", "newer_version_id",
				pgColPublishedAtMs, pgColEndedAtMs, "attempt_count", "next_attempt_ms", pgColClaimID,
				"outage_since_ms", "notified_at_ms",
			},
			orderBy: []string{pgColNamespaceID, "trigger_id", pgColVersionID},
		}},
		pgBreakGlassPassTables(),
		pgSourceSnapshotTables(),
	)
}

// pgSweepTables lists the cursors of the registry and job artifact sweeps
// and the registry blob holds. A backup omits them and a restore clears them.
func pgSweepTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   backup.TableJobArtifactSweepCursor,
			columns: []string{"id", "after_job_id", pgColUpdatedAtMs},
			orderBy: []string{"id"},
		},
		{
			table:   backup.TableRegistryBlobHolds,
			columns: []string{pgColNamespaceID, pgColSHA256, pgColHolder, pgColPurpose, pgColExpiresAtMs},
			orderBy: []string{pgColNamespaceID, pgColSHA256, pgColHolder},
		},
		{
			table:   backup.TableRegistrySweepCursor,
			columns: []string{"id", "after_key", pgColUpdatedAtMs},
			orderBy: []string{"id"},
		},
	}
}

// pgBreakGlassPassTables lists the table of the break-glass passes of gates
// in error: a backup leaves it out, and a restore empties it.
func pgBreakGlassPassTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableGateBreakGlassPasses,
			columns: []string{
				"id", pgColNamespaceID, pgColHolder, pgColUnitID, "operation_kind", "record_id", pgColReason,
				"issued_at_ms", pgColExpiresAtMs, "used_at_ms", "used_record_id", "final_gates", "unanswered_gates",
			},
			orderBy: []string{"id"},
		},
	}
}

// pgSessionKeyTables lists the table of the session key ring: a backup
// leaves it out, and a restore empties it.
func pgSessionKeyTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableSessionKeys,
			columns: []string{
				"id", pgColWrapperID, sinkColCiphertext, pgColCreatedAtMs, "seals_from_ms", "seals_until_ms",
				pgColRetiredAtMs,
			},
			orderBy: []string{"id"},
		},
	}
}

func pgUploadAttemptTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "plan_upload_attempts",
			columns: []string{
				pgColAttemptID,
				pgColNamespaceID,
				pgColWorkspaceID,
				"display_key",
				"apply_key",
				pgColCreatedAtMs,
			},
			orderBy: []string{pgColAttemptID},
		},
	}
}

const (
	pgColAttemptID  = "attempt_id"
	pgColSessionID  = "session_id"
	pgColStoredSize = "stored_size"
	pgColStoredMD5  = "stored_md5"
	pgColStep       = "step"
)

// pgColClaimToken is the column that holds the token of a claim.
const pgColClaimToken = "claim_token"

// pgDurableExpiries is the emptied table of the counted expiries.
func pgDurableExpiries() pgCopyTable {
	return pgCopyTable{
		table:   backup.TableDurableExpiries,
		columns: []string{pgColOperationID, pgColClaimToken, pgColOwner, "expired_at_ms"},
		orderBy: []string{pgColOperationID, pgColClaimToken},
	}
}

// pgEmptiedBaseTables lists the emptied tables that are not claim tables.
func pgEmptiedBaseTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableIdempotencyRecords,
			columns: []string{
				sinkColPrincipal, "method", "path", "idem_key", "fingerprint", "token", "status", "headers", pgColBody,
				pgColCreatedAtMs,
			},
			orderBy: []string{sinkColPrincipal, "method", "path", "idem_key"},
		},
		{
			table:   backup.TableIdempotencyServerKey,
			columns: []string{"id", "wrapped_key", pgColWrapperID},
			orderBy: []string{"id"},
		},
		pgDurableExpiries(),
		{
			table:   backup.TableDurableHeartbeats,
			columns: []string{pgColOwner, pgColAtMs, "lease_ms"},
			orderBy: []string{pgColOwner},
		},
		{
			table:   backup.TableGitHostEventReceiptCount,
			columns: []string{"id", "receipts", "max_receipts"},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableGitHostEventReceipts,
			columns: []string{
				pgColKind, "delivery_id", "body_digest", pgColInstallationID, "event_kind", "repo", "review_id",
				"received_at_ms",
			},
			orderBy: []string{pgColKind, "delivery_id"},
		},
		{
			table:   backup.TableLocalUserResets,
			columns: pgLocalUserResetColumns(),
			orderBy: []string{"id"},
		},
		{
			table:   backup.TablePasskeyChallenges,
			columns: pgPasskeyChallengeColumns(),
			orderBy: []string{pgColDigest},
		},
		{
			table:   backup.TableFirstAdministratorCodes,
			columns: pgFirstAdministratorCodeColumns(),
			orderBy: []string{"id"},
		},
		{
			table: backup.TableJobTokens,
			columns: []string{
				pgColDigest, pgColNamespaceID, "starter_id", pgColJobID, pgColUnitTool,
				pgColUnitID, "claim_operation", pgColClaimToken, pgColExpiresAtMs, pgColCreatedAtMs,
			},
			orderBy: []string{"digest"},
		},
		{
			table:   backup.TableProfileOpenSessions,
			columns: pgProfileOpenSessionColumns(),
			orderBy: []string{pgColNamespaceID, "id"},
		},
		{
			table: backup.TableUnitState,
			columns: []string{
				pgColUnitID, pgColNamespaceID, "version_id", "restored_version_id", "final_version_id",
				"final_commit", "final_job", "final_at_ms",
			},
			orderBy: []string{pgColUnitID},
		},
	}
}

// pgEmptiedAgentTables lists the emptied tables of the agent connection.
func pgEmptiedAgentTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   "agent_connection_pending",
			columns: []string{pgColProbeID, pgColProxyDocument, pgColVersion, pgColCreatedAtMs},
			orderBy: []string{pgColProbeID},
		},
		{
			table:   "agent_probes",
			columns: []string{pgColProbeID, pgColStartedAtMs, "document_hash", pgColState},
			orderBy: []string{pgColProbeID},
		},
	}
}

// pgCopyClaimTables holds the COPY columns of the tables of the apply claims.
// A backup leaves them out.
func pgCopyClaimTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableWorkspaceClaimTouches,
			columns: []string{
				pgColWorkspaceID,
				pgColSeq,
				"version_id",
				"addresses",
				"finalized_at_ms",
				"all_addresses",
			},
			orderBy: []string{pgColWorkspaceID, pgColSeq},
		},
		{
			table:   backup.TableWorkspaceClaimWaits,
			orderBy: []string{pgColWorkspaceID, pgColSeq},
			columns: []string{
				pgColWorkspaceID, pgColSeq, pgColNamespaceID, "job_id", pgColClaimID, "plan_id",
				"holder_id", sinkColPrincipal, "trigger_name", "strict_case", "holder_case", "successor_id",
			},
		},
		{
			table: backup.TableWorkspaceClaims,
			columns: []string{
				"id",
				pgColWorkspaceID,
				pgColSeq,
				"base",
				"addresses",
				sinkColPrincipal,
				"job_id",
				"trigger_name",
				pgColState,
				pgColStartedAtMs,
				pgColEndedAtMs,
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
			orderBy: []string{"id"},
		},
	}
}

// pgCopySessionTables holds the COPY columns of the session and sign-in
// request tables.
func pgCopySessionTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "sessions",
			columns: []string{
				"id", pgColPrincipalID, pgColDigest, "provider", pgColCreatedAtMs, "last_seen_at_ms", "auth_time_ms",
				pgColEndedAtMs, pgColEndReason, "sign_in_reason", "source_ip", "user_agent", "generation",
			},
			orderBy: []string{"id"},
		},
		{
			table:   "oidc_providers",
			columns: []string{pgColProviderID, pgColIssuer, pgColCreatedAtMs},
			orderBy: []string{pgColProviderID},
		},
		{
			table:   "installation_secret_keys",
			columns: []string{pgColScopeID, pgColWrapperID, "ciphertext", pgColCreatedAtMs},
			orderBy: []string{"scope_id"},
		},
		{
			table: "sign_in_providers",
			columns: []string{
				pgColProviderID, "issuer", pgColDisplayName, "client_id", "client_secret", "scopes", "auto_create",
				pgColEnabled, pgColCreatedAtMs, pgColUpdatedAtMs, "version", "mode", "authorization_url", "token_url",
				"userinfo_url", "name_claim", "username_claim", "email_claim", "cas_server_url",
				"cas_subject_attribute", "header_preset", "header_name", "header_issuer", "header_audience",
				"header_key_url", "header_signer_arn", "header_client_id", "header_trusted_proxies",
				"directory_url", "directory_settings",
			},
			orderBy: []string{pgColProviderID},
		},
	}
}

// pgCopyPrincipalsTable holds the COPY columns of the principals table.
func pgCopyPrincipalsTable() pgCopyTable {
	return pgCopyTable{
		table: backup.TablePrincipals,
		columns: []string{
			"id", pgColSubject, "display_name", pgColKind, pgColSource, pgColCreatedAtMs, pgColUpdatedAtMs,
			pgColDeletedAtMs, "disabled_at_ms", "last_active_at_ms", "last_sign_in_at_ms", pgColNamespaceID,
			"break_glass", pgColName,
		},
		orderBy: []string{"id"},
	}
}

// pgCopyIdentityTables holds the COPY columns of the principal, group,
// role and grant tables (ADR 52).
func pgCopyIdentityTables() []pgCopyTable {
	return append(pgCopyPrincipalTables(), pgCopyGrantTables()...)
}

// pgCopyPrincipalTables holds the COPY columns of the principal, group,
// member and token tables.
func pgCopyPrincipalTables() []pgCopyTable {
	return []pgCopyTable{
		pgCopyPrincipalsTable(),
		{
			table: backup.TablePrincipalGroups,
			columns: []string{
				"id", pgColName, "name_key", "description", pgColSource, pgColCreatedAtMs, pgColUpdatedAtMs,
				pgColDeletedAtMs, "closed_to_identity_provider", "trusted_by", "trusted_at_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableGroupMembers,
			columns: []string{
				pgColGroupID, pgColPrincipalID, "added_at_ms", "removed_at_ms", pgColSource, pgColSourceID,
				pgColState, "suspended_at_ms", "pinned",
			},
			orderBy: []string{pgColGroupID, pgColPrincipalID, "added_at_ms"},
		},
		{
			table: backup.TableGroupMappings,
			columns: []string{
				pgColSource, pgColSourceID, "claim_value", pgColGroupID, pgColCreatedBy, pgColCreatedAtMs,
			},
			orderBy: []string{pgColSource, pgColSourceID, "claim_value", pgColGroupID},
		},
		{
			table: "member_removal_alerts",
			columns: []string{
				pgColSourceKind, pgColSourceID, "alerted_at_ms",
			},
			orderBy: []string{pgColSourceKind, pgColSourceID},
		},
		{
			table: "member_removals",
			columns: []string{
				"id", pgColSourceKind, pgColSourceID, pgColGroupID, "removed", "members_before", pgColAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableTempAdmins,
			columns: []string{
				pgColPrincipalID, pgColSubject, pgColExpiresAtMs, pgColCreatedAtMs, pgColCreatedBy, pgColReason,
				pgColEndedAtMs, "review_opened_at_ms",
			},
			orderBy: []string{pgColPrincipalID},
		},
		{
			table: backup.TableAccessTokens,
			columns: []string{
				"id",
				"ip_allowlist",
				pgColPrincipalID,
				pgColName,
				pgColKind,
				pgColDigest,
				pgColCreatedAtMs,
				pgColExpiresAtMs,
				"last_used_at_ms",
				"revoked_at_ms",
				"replaced_by",
				pgColCreatedBy,
				"maker_id",
				"disabled_at_ms",
			},
			orderBy: []string{"id"},
		},
	}
}

// pgCopyGrantTables holds the COPY columns of the role, grant and policy
// tables.
func pgCopyGrantTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableRoles,
			columns: []string{
				"id", pgColName, "name_key", "description", "actions", pgColCreatedAtMs, pgColUpdatedAtMs,
				pgColDeletedAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableGrants,
			columns: []string{
				"id", pgColSubject, "subject_kind", "subject_id", "role", pgColObject, "target", "object_kind",
				pgColNamespace, "condition", pgColCreatedAtMs, pgColCreatedBy, "revoked_at_ms", "revoked_by",
				pgColExpiresAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: "access_token_policy",
			columns: []string{
				"id", "max_lifetime_ms", "inactivity_ms", "disable_tokens", "disable_accounts",
				"disable_break_glass", pgColUpdatedAtMs, "exchange_lifetime_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table:   "session_policy",
			columns: []string{"id", "idle_ms", "max_length_ms", pgColUpdatedAtMs, "token_freshness_ms"},
			orderBy: []string{"id"},
		},
		pgProbeUsage(),
		{
			table:   "agent_hmac_key",
			columns: []string{sinkColRef, sinkColCiphertext},
			orderBy: []string{sinkColRef},
		},
		{
			table: "agent_secret_items",
			columns: []string{
				sinkColRef, pgColName, sinkColCiphertext, pgColCreatedAtMs, "changed_at_ms", agentColLastUsedAtMs,
			},
			orderBy: []string{sinkColRef},
		},
		{
			table:   "agent_connection_current",
			columns: []string{sinkColRef, pgColProxyDocument, pgColVersion, pgColCreatedAtMs, "changed_at_ms"},
			orderBy: []string{sinkColRef},
		},
		{
			table:   "agent_secret_refs",
			columns: []string{sinkColRef, pgColSecret},
			orderBy: []string{sinkColRef, pgColSecret},
		},
		{
			table:   "agent_egress_allowlist",
			columns: []string{"id", pgColUpdatedAtMs},
			orderBy: []string{"id"},
		},
		{
			table:   "agent_egress_allowlist_hosts",
			columns: []string{"id", agentColHost},
			orderBy: []string{"id"},
		},
		{
			table:   "agent_egress_allowlist_rules",
			columns: []string{"id", "cidr", "port", "http"},
			orderBy: []string{"id"},
		},
	}
}

// pgCopySpec returns the COPY description of table, which must be in
// backup.Tables.
func pgCopySpec(table string) (pgCopyTable, error) {
	for _, spec := range pgCopyTables() {
		if spec.table == table {
			return spec, nil
		}
	}

	return pgCopyTable{}, fmt.Errorf("backup table %q has no COPY column list: %w", table, backup.ErrCoverage)
}

// pgControlSpec returns the column list of table, which must be in
// backup.ControlTables.
func pgControlSpec(table string) (pgCopyTable, error) {
	for _, spec := range pgControlTables() {
		if spec.table == table {
			return spec, nil
		}
	}

	return pgCopyTable{}, fmt.Errorf("control table %q has no column list: %w", table, backup.ErrCoverage)
}

// pgEmptiedSpec returns the column list of the table of backup.EmptiedTables or
// backup.DerivedTables.
// It returns backup.ErrCoverage for a table with no list.
func pgEmptiedSpec(table string) (pgCopyTable, error) {
	for _, spec := range pgEmptiedTables() {
		if spec.table == table {
			return spec, nil
		}
	}

	return pgCopyTable{}, fmt.Errorf("emptied table %q has no column list: %w", table, backup.ErrCoverage)
}

// checkEmptiedColumns compares the column list of each table of
// backup.EmptiedTables and backup.DerivedTables with the live columns. Every such table needs a list.
// Without this loop a table with no list would skip its column check, because
// the check of unknown tables reads the table names only.
func (s *Store) checkEmptiedColumns(ctx context.Context) error {
	for _, table := range slices.Concat(backup.EmptiedTables, backup.DerivedTables()) {
		spec, err := pgEmptiedSpec(table)
		if err != nil {
			return err
		}

		if checkErr := s.checkColumns(ctx, spec); checkErr != nil {
			return checkErr
		}
	}

	return nil
}

// CheckCoverage implements backup.Coverage: it compares the COPY column list of
// each table of backup.Tables and the column list of each table of
// backup.ControlTables with the columns that the schema holds for the table.
// A table without a list, a column that differs, or a live table in neither
// list fails with backup.ErrCoverage.
func (s *Store) CheckCoverage(ctx context.Context) error {
	for _, table := range backup.Tables {
		spec, err := pgCopySpec(table)
		if err != nil {
			return err
		}

		if checkErr := s.checkColumns(ctx, spec); checkErr != nil {
			return checkErr
		}
	}

	for _, table := range backup.ControlTables {
		spec, err := pgControlSpec(table)
		if err != nil {
			return err
		}

		if checkErr := s.checkColumns(ctx, spec); checkErr != nil {
			return checkErr
		}
	}

	if err := s.checkEmptiedColumns(ctx); err != nil {
		return err
	}

	if err := s.checkNoUnknownTables(ctx); err != nil {
		return err
	}

	return s.checkPortableColumns(ctx)
}

// checkColumns compares the column list of spec with the live columns of its
// table.
func (s *Store) checkColumns(ctx context.Context, spec pgCopyTable) error {
	live, err := s.liveColumns(ctx, spec.table)
	if err != nil {
		return err
	}

	return backup.CheckColumns(spec.table, spec.columns, live)
}

// checkNoUnknownTables fails with ErrCoverage when the schema holds a data
// table in neither backup.Tables nor backup.ControlTables.
func (s *Store) checkNoUnknownTables(ctx context.Context) error {
	live, err := s.SchemaTables(ctx)
	if err != nil {
		return err
	}

	known := make(map[string]bool, len(backup.Tables)+len(backup.ControlTables)+len(backup.EmptiedTables))
	for _, table := range backup.Tables {
		known[table] = true
	}

	for _, table := range backup.ControlTables {
		known[table] = true
	}

	for _, table := range slices.Concat(backup.EmptiedTables, backup.DerivedTables()) {
		known[table] = true
	}

	for _, table := range live {
		if !known[table] {
			return fmt.Errorf("schema holds table %q in neither the backup nor the control list: %w",
				table, backup.ErrCoverage)
		}
	}

	return nil
}

// checkPortableColumns compares the portable spec with the live columns of each
// table. The PostgreSQL names of the portable columns are the portable names
// (ADR 42, decision 3), and the export writes the spec, so the spec must match the
// schema.
func (s *Store) checkPortableColumns(ctx context.Context) error {
	for _, spec := range backup.PortableTables() {
		listed := make([]string, 0, len(spec.Columns))
		for _, column := range spec.Columns {
			listed = append(listed, column.Name)
		}

		live, err := s.liveColumns(ctx, spec.Table)
		if err != nil {
			return err
		}

		if checkErr := backup.CheckColumns(spec.Table, listed, live); checkErr != nil {
			return checkErr
		}
	}

	return nil
}

// liveColumns returns the column names of table in the live or the control
// schema, in ordinal order. The control schema appends _control to the
// current schema, so each live schema keeps its own control tables.
func (s *Store) liveColumns(ctx context.Context, table string) ([]string, error) {
	rows, err := statementOf(`SELECT column_name FROM information_schema.columns`+
		` WHERE table_schema IN (current_schema(), current_schema() || '_control')`+
		` AND table_name = $1 ORDER BY ordinal_position`).query(ctx, s.reads, table)
	if err != nil {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrSchemaRead)
	}

	defer rows.Close()

	var columns []string

	for rows.Next() {
		var column string

		if scanErr := rows.Scan(&column); scanErr != nil {
			return nil, fmt.Errorf("scan column of table %q: %w", table, backup.ErrSchemaRead)
		}

		columns = append(columns, column)
	}

	if iterErr := rows.Err(); iterErr != nil {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrSchemaRead)
	}

	return columns, nil
}

// pgIdent quotes one identifier. Table and column names come from the
// constant spec above, never from the network.
//
// Defense in depth: Open refuses a live schema name that checkIdent refuses,
// and the other names come from the code. pgIdent still doubles each double
// quote, so that a name from a new caller that skips checkIdent cannot end
// the quoted identifier.
func pgIdent(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

// errIdentifier reports a schema, table or column name that is not a plain
// SQL identifier.
var errIdentifier = errors.New("name is not a plain SQL identifier")

// plainIdent matches a plain SQL identifier: a letter or an underscore, then
// letters, digits and underscores.
var plainIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkIdent returns errIdentifier when name is not a plain SQL identifier.
func checkIdent(name string) error {
	if !plainIdent.MatchString(name) {
		return errIdentifier
	}

	return nil
}

// pgAttrs is the manifest subset the SQL data determines, without row counts.
type pgAttrs struct {
	installations []string
	wrappers      []string
	blobs         []backup.BlobRef
	// registryFiles holds the registry file entries of each namespace, keyed
	// by the stable namespace ID.
	registryFiles map[string][]backup.RegistryFileEntry
	// unverified holds the keys that rows name and the backup does not copy.
	unverified []string
	version    int
}

// backupAttrs reads the primary installations, wrapper IDs, blob references and
// schema version. Export calls it in the capture transaction, so the values
// match the captured rows; summarize calls it after the load.
func backupAttrs(ctx context.Context, q *db.Queries, qr pgQuerier) (pgAttrs, error) {
	installations, err := q.BackupPrimaryInstallations(ctx)
	if err != nil {
		return pgAttrs{}, fmt.Errorf("select backup installations: %w", err)
	}

	wrappers, err := q.BackupWrapperIDs(ctx)
	if err != nil {
		return pgAttrs{}, fmt.Errorf("select backup wrappers: %w", err)
	}

	rows, err := q.BackupBlobs(ctx)
	if err != nil {
		return pgAttrs{}, fmt.Errorf("select backup blobs: %w", err)
	}

	rowRefs := make([]backup.BlobRef, 0, len(rows))

	for _, row := range rows {
		ref, refErr := backupBlobRef(row)
		if refErr != nil {
			return pgAttrs{}, refErr
		}

		rowRefs = append(rowRefs, ref)
	}

	// The collector starts with the references of the rows above, so all
	// references stay in one slice and the sort below orders it in place.
	collector := blobrefs.NewCollector(rowRefs)
	if addErr := addStoredBlobRefs(ctx, qr, pgIdent, collector); addErr != nil {
		return pgAttrs{}, addErr
	}

	gathered := collector.BackupRefs()
	blobs := gathered.Refs
	slices.SortFunc(blobs, func(a, b backup.BlobRef) int { return strings.Compare(a.Key, b.Key) })

	var version int64

	// schema_migrations is runtime bookkeeping, not a migration, so no sqlc
	// query covers it; the adapter reads it directly.
	stmt := statementOf(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`)

	if err := stmt.queryRow(ctx, qr).Scan(&version); err != nil {
		return pgAttrs{}, fmt.Errorf("read schema version: %w", err)
	}

	if installations == nil {
		installations = []string{}
	}

	if wrappers == nil {
		wrappers = []string{}
	}

	return pgAttrs{
		installations: installations,
		wrappers:      wrappers,
		blobs:         blobs,
		registryFiles: gathered.RegistryFiles,
		unverified:    gathered.Unverified,
		version:       int(version),
	}, nil
}

// backupBlobRef converts one blob row into a manifest reference. The MD5
// column always holds 16 bytes; anything else is corrupt data. Size and MD5
// stay those of the plain bytes; sealed versions mark their references
// sealed, so the backup opens them to check and stores the sealed bytes.
func backupBlobRef(row db.BackupBlobsRow) (backup.BlobRef, error) {
	if len(row.Md5) != pgMD5Len {
		return backup.BlobRef{}, fmt.Errorf(
			"backup blob %q holds an MD5 of %d bytes: %w",
			row.ContentKey,
			len(row.Md5),
			backup.ErrCorrupt,
		)
	}

	var md5 [pgMD5Len]byte

	copy(md5[:], row.Md5)

	return backup.BlobRef{MD5: md5, Key: row.ContentKey, Size: row.Size, Sealed: row.Sealed}, nil
}

// stagingSchemaPrefix prefixes every staging schema name. The prefix check in
// dropStagingSchema keeps a programming error from dropping a live schema.
const stagingSchemaPrefix = "restore_stage_"

// stagingInput groups what buildStaging needs: the staging schema, the step that
// loads its tables, the manifest summary, the time of the restore and the kind
// of the live installation.
type stagingInput struct {
	load      func(ctx context.Context, schema string) error
	want      backup.Summary
	staging   string
	live      installation.Kind
	restoreAt time.Time
}

// buildStaging creates the staging schema, loads and checks the dump, and keeps
// the schema as the staging area. A failure drops the schema: the live tables
// stay unchanged.
func (s *Store) buildStaging(ctx context.Context, in stagingInput) (backup.Summary, error) {
	sum, err := s.buildChecked(ctx, in)
	if err != nil {
		return backup.Summary{}, err
	}

	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if s.stagingSchema != "" {
		if dropErr := s.dropStagingSchema(context.WithoutCancel(ctx), s.stagingSchema); dropErr != nil {
			// The new schema is not kept, so it goes too.
			return backup.Summary{}, errors.Join(dropErr, s.dropStagingSchema(context.WithoutCancel(ctx), in.staging))
		}
	}

	s.stagingSchema = in.staging

	return sum, nil
}

// buildChecked creates the staging schema in.staging, loads and checks the
// dump, and returns its summary. A failure drops the schema: the live tables
// stay unchanged.
func (s *Store) buildChecked(ctx context.Context, in stagingInput) (backup.Summary, error) {
	kept := false

	defer func() {
		if !kept {
			// Best-effort cleanup of the scratch schema after a failed stage.
			_ = s.dropStagingSchema(context.WithoutCancel(ctx), in.staging) //nolint:errcheck // Best-effort cleanup.
		}
	}()

	if createErr := s.createStagingSchema(ctx, in.staging); createErr != nil {
		return backup.Summary{}, createErr
	}

	if loadErr := in.load(ctx, in.staging); loadErr != nil {
		return backup.Summary{}, loadErr
	}

	checkErr := s.inLongTx(ctx, backupBound(), defaultTx(), func(tx pgx.Tx) error {
		if err := checkStaged(ctx, tx, in.staging, in.restoreAt); err != nil {
			return err
		}

		return checkStagedClassifications(ctx, tx, in.staging, in.live)
	})
	if checkErr != nil {
		return backup.Summary{}, checkErr
	}

	sum, err := s.summarizeStaging(ctx, in.staging, in.want)
	if err != nil {
		return backup.Summary{}, err
	}

	if blobErr := checkStagedBlobData(sum, in.want); blobErr != nil {
		return backup.Summary{}, blobErr
	}

	kept = true

	return sum, nil
}

// checkStaged runs the checks of the staged rows in q: the staging name, the
// sealed state, the namespace IDs, the owned rows, the tag values, the grants and the
// memberships of principals of a namespace, the removal alert markers, the
// feature rows and the hash chain of the audit log. q is the handle of the transaction, so a check can read the
// clock of the store in it.
func checkStaged(ctx context.Context, q db.DBTX, staging string, restoreAt time.Time) error {
	if identErr := checkStagingIdent(staging); identErr != nil {
		return identErr
	}

	if sealedErr := checkStagedSealedState(ctx, q, staging); sealedErr != nil {
		return sealedErr
	}

	if idsErr := checkStagedNamespaceIDs(ctx, q, staging); idsErr != nil {
		return idsErr
	}

	if ownedErr := checkStagedOwnedRows(ctx, q, staging); ownedErr != nil {
		return ownedErr
	}

	if tagsErr := checkStagedStackTags(ctx, q, staging); tagsErr != nil {
		return tagsErr
	}

	if principalErr := checkStagedPrincipalRows(ctx, q, staging); principalErr != nil {
		return principalErr
	}

	if markerErr := checkStagedRemovalAlerts(ctx, q, staging, restoreAt); markerErr != nil {
		return markerErr
	}

	if featureErr := checkStagedFeatureRows(ctx, q, staging, restoreAt); featureErr != nil {
		return featureErr
	}

	return checkStagedAuditChain(ctx, q, staging)
}

// checkStagedPrincipalRows runs the checks of the staged principals, grants and
// memberships in q: the housekeeping principals, the grant IDs, the grants and
// the memberships of principals of a namespace, and the memberships of the
// housekeeping principals.
func checkStagedPrincipalRows(ctx context.Context, q db.DBTX, staging string) error {
	if err := checkStagedHousekeepingPrincipals(ctx, q, staging); err != nil {
		return err
	}

	if idErr := checkStagedGrantIDs(ctx, q, staging); idErr != nil {
		return idErr
	}

	if grantErr := checkStagedNamespacePrincipalGrants(ctx, q, staging); grantErr != nil {
		return grantErr
	}

	if memberErr := checkStagedNamespacePrincipalMemberships(ctx, q, staging); memberErr != nil {
		return memberErr
	}

	return checkStagedHousekeepingMemberships(ctx, q, staging)
}

// summarizeStaging reads the summary of the staging schema: the dialect, the
// schema version the staging schema_migrations records, the primary installations, the
// wrapper IDs, the row count of each table, and the blob references. The live
// tables stay out of every query: each one names the staging schema. A staged
// version that differs from the manifest reports ErrCorrupt.
func (s *Store) summarizeStaging(
	ctx context.Context, staging string, want backup.Summary,
) (backup.Summary, error) {
	var sum backup.Summary

	err := s.inLongTx(ctx, backupBound(), defaultTx(), func(tx pgx.Tx) error {
		var readErr error

		sum, readErr = summarizeStagingIn(ctx, tx, staging, want)

		return readErr
	})
	if err != nil {
		return backup.Summary{}, err
	}

	return sum, nil
}

// summarizeStagingIn is summarizeStaging in q.
func summarizeStagingIn(
	ctx context.Context, q pgQuerier, staging string, want backup.Summary,
) (backup.Summary, error) {
	installations, err := stagingStrings(ctx, q, staging, "namespaces", "primary_installation")
	if err != nil {
		return backup.Summary{}, err
	}

	wrappers, err := stagingWrapperIDs(ctx, q, staging)
	if err != nil {
		return backup.Summary{}, err
	}

	counts := make(map[string]int64, len(backup.Tables))

	for _, table := range backup.Tables {
		count, countErr := stagingCount(ctx, q, staging, table)
		if countErr != nil {
			return backup.Summary{}, countErr
		}

		counts[table] = count
	}

	stagedRefs, err := stagingBlobRefs(ctx, q, staging)
	if err != nil {
		return backup.Summary{}, err
	}

	stagedTable := func(table string) string { return stagingTable(staging, table) }

	collector := blobrefs.NewCollector(stagedRefs)
	if addErr := addStoredBlobRefs(ctx, q, stagedTable, collector); addErr != nil {
		return backup.Summary{}, addErr
	}

	blobs := collector.Refs()

	version, err := stagingSchemaVersion(ctx, q, staging)
	if err != nil {
		return backup.Summary{}, err
	}

	if version != want.SchemaVersion {
		return backup.Summary{}, fmt.Errorf(
			"staged backup schema version %d differs from manifest %d: %w",
			version,
			want.SchemaVersion,
			backup.ErrCorrupt,
		)
	}

	return backup.Summary{
		LeftOutJobs:          backup.LeftOutJobs{Count: 0, Jobs: nil},
		Dialect:              backup.DialectPostgres,
		PrimaryInstallations: installations,
		WrapperIDs:           wrappers,
		RowCounts:            counts,
		Blobs:                blobs,
		RegistryFiles:        collector.RegistryFiles(),
		Unverified:           collector.Unverified(),
		SchemaVersion:        version,
	}, nil
}

// DiscardStaging implements backup.CheckStore: it drops the staging schema, if
// any. It leaves the live tables unchanged.
func (s *Store) DiscardStaging(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("discard staging area: %w", err)
	}

	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if s.stagingSchema == "" {
		return nil
	}

	if err := s.dropStagingSchema(ctx, s.stagingSchema); err != nil {
		return err
	}

	s.stagingSchema = ""

	return nil
}

// stagingRandBytes is the entropy of one staging schema name in bytes, as hex.
const stagingRandBytes = 8

// newStagingSchema returns a fresh staging schema name: the staging prefix
// with hex entropy. The name holds letters, digits and underscores only, so
// pgIdent quotes it safely.
func newStagingSchema() (string, error) {
	raw := make([]byte, stagingRandBytes)

	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("name staging schema: %w", err)
	}

	return stagingSchemaPrefix + hex.EncodeToString(raw), nil
}

// createStagingSchema creates the staging schema and replays every migration
// in it, so its tables with their foreign keys match the live schema. The
// migration DDL runs with the search path on the staging schema and its own
// control schema: the live tables stay untouched. It records every migration in the staging
// schema_migrations, so the staged data carries its own schema version.
func (s *Store) createStagingSchema(ctx context.Context, staging string) error {
	all, err := migrate.Load(migrations, "migrations")
	if err != nil {
		return err
	}

	if err := s.createSchema(ctx, staging); err != nil {
		return fmt.Errorf("create staging schema: %w", err)
	}

	opts := pgx.TxOptions{
		IsoLevel:       pgx.ReadCommitted,
		AccessMode:     pgx.ReadWrite,
		DeferrableMode: pgx.NotDeferrable,
		BeginQuery:     "",
		CommitQuery:    "",
	}

	return s.inLongTx(ctx, backupBound(), opts, func(tx pgx.Tx) error {
		// The control schema of the staging schema comes second. The migration
		// that moves the installation table makes it, and a later migration
		// that changes a control table finds the table through it.
		path := pgIdent(staging) + ", " + pgIdent(staging+"_control")
		if _, err := statementOf("SET LOCAL search_path TO "+path).exec(ctx, tx); err != nil {
			return fmt.Errorf("set staging search path: %w", err)
		}

		const createMigrations = `CREATE TABLE schema_migrations (
			version BIGINT NOT NULL PRIMARY KEY,
			name    TEXT   NOT NULL
		)`

		if _, err := statementOf(createMigrations).exec(ctx, tx); err != nil {
			return fmt.Errorf("create staging schema_migrations: %w", err)
		}

		for _, m := range all {
			// No arguments, so pgx uses the simple protocol, which allows
			// several statements, as the migration runner does.
			if _, err := statementOf(m.SQL).exec(ctx, tx); err != nil {
				return fmt.Errorf("build staging schema at migration %s: %w", m.Name, err)
			}

			if err := recordMigration(ctx, tx, m); err != nil {
				return fmt.Errorf("record staging migration: %w", err)
			}
		}

		return nil
	})
}

// stagingSchemaVersion returns the highest migration version the staging
// schema records in its own schema_migrations.
func stagingSchemaVersion(ctx context.Context, pool pgQuerier, staging string) (int, error) {
	var version int64

	query := "SELECT COALESCE(MAX(version), 0) FROM " + stagingTable(staging, "schema_migrations")

	if err := statementOf(query).queryRow(ctx, pool).Scan(&version); err != nil {
		return 0, fmt.Errorf("read staged schema version: %w", err)
	}

	return int(version), nil
}

// stagingTable qualifies table in staging for the hand-written staging
// queries. Both names come from constants, never from the network.
func stagingTable(staging, table string) string {
	return pgIdent(staging) + "." + pgIdent(table)
}

// checkStagedSealedState refuses a staged backup with a state version that
// is not sealed: every stored version is sealed, so an import with a plain
// row fails instead of serving plain state.
func checkStagedSealedState(ctx context.Context, pool pgQuerier, staging string) error {
	var unsealed bool

	query := "SELECT EXISTS(SELECT 1 FROM " + stagingTable(staging, "state_versions") + " WHERE NOT sealed)"
	if err := statementOf(query).queryRow(ctx, pool).Scan(&unsealed); err != nil {
		return fmt.Errorf("read staged state versions: %w", backup.ErrExportRead)
	}

	if unsealed {
		return fmt.Errorf("import holds an unsealed state version: %w", workspace.ErrUnsealedState)
	}

	return nil
}

// checkStagedNamespaceIDs refuses a staged backup with a namespace whose ID is
// not a valid namespace ID, or whose failover version no installation can
// reach. A backup is not authenticated, and one such version would leave no
// number for a later restore. It returns ErrCorrupt.
func checkStagedNamespaceIDs(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT s.name, s.id, s.failover_version, " +
		"GREATEST((SELECT COALESCE(MAX(n.failover_version), 0) FROM namespaces AS n), " +
		"(SELECT i.failover_version_floor FROM installation AS i WHERE i.id = 1)) FROM " +
		stagingTable(staging, "namespaces") + " AS s"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged namespaces: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			name, id      string
			version, used int64
		)

		if scanErr := rows.Scan(&name, &id, &version, &used); scanErr != nil {
			return fmt.Errorf("read staged namespaces: %w", backup.ErrExportRead)
		}

		if _, parseErr := namespace.ParseID(id); parseErr != nil {
			return fmt.Errorf("staged namespace %q has an invalid ID: %w: %w", name, parseErr, backup.ErrCorrupt)
		}

		if versionErr := codec.CheckBackupFailoverVersion(name, version, used); versionErr != nil {
			return versionErr
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged namespaces: %w", backup.ErrExportRead)
	}

	return nil
}

// stagingWrapperIDs returns the distinct wrapper IDs of the namespace keys and
// of the installation keys and the item keys that are not shredded in the staging
// schema, ordered, never nil.
func stagingWrapperIDs(ctx context.Context, pool pgQuerier, staging string) ([]string, error) {
	keys, err := stagingStrings(ctx, pool, staging, "secret_keys", pgColWrapperID)
	if err != nil {
		return nil, err
	}

	installationKeys, err := stagingStrings(ctx, pool, staging, "installation_secret_keys", pgColWrapperID)
	if err != nil {
		return nil, err
	}

	items, err := stagingItemKeyWrapperIDs(ctx, pool, staging)
	if err != nil {
		return nil, err
	}

	out := slices.Concat(keys, installationKeys, items)
	slices.Sort(out)

	return slices.Compact(out), nil
}

// stagingStrings returns the distinct values of column in the staging table,
// ordered, never nil.
func stagingStrings(
	ctx context.Context, pool pgQuerier, staging, table, column string,
) ([]string, error) {
	return queryStrings(
		ctx,
		pool,
		"SELECT DISTINCT "+pgIdent(column)+" FROM "+stagingTable(staging, table)+" ORDER BY "+pgIdent(column),
	)
}

// stagingItemKeyWrapperIDs returns the distinct wrapper IDs of the item keys
// in the staging schema that are not shredded, ordered, never nil. A shredded
// key has no key blob left to open, so its wrapper does not count.
func stagingItemKeyWrapperIDs(ctx context.Context, pool pgQuerier, staging string) ([]string, error) {
	return queryStrings(
		ctx, pool, "SELECT DISTINCT wrapper_id FROM "+stagingTable(staging, "item_keys")+
			" WHERE shredded_at_ms = 0 ORDER BY wrapper_id",
	)
}

// queryStrings runs a query that returns one text column, and returns the
// values, never nil. The query text comes from this package, never from the
// network.
func queryStrings(ctx context.Context, pool pgQuerier, query string) ([]string, error) {
	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("read staged backup summary: %w", err)
	}

	defer rows.Close()

	out := []string{}

	for rows.Next() {
		var value string

		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("read staged backup summary: %w", err)
		}

		out = append(out, value)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read staged backup summary: %w", err)
	}

	return out, nil
}

// stagingCount returns the row count of the staging table. The table name
// comes from the allowlist backup.Tables, never from the network.
func stagingCount(ctx context.Context, pool pgQuerier, staging, table string) (int64, error) {
	var count int64

	stmt := statementOf("SELECT COUNT(*) FROM " + stagingTable(staging, table))

	if err := stmt.queryRow(ctx, pool).Scan(&count); err != nil {
		return 0, fmt.Errorf("count staged table %s: %w", table, err)
	}

	return count, nil
}

// stagingBlobRefs reads the blob references of the staging schema: every blob
// key the staged finalized state versions, the staged checkpoints, the staged journal
// batches and the staged item keys that are not shredded name, with the size and MD5 of the plain bytes, ordered by
// key.
// Sealed state versions mark their references sealed; checkpoint and journal
// blobs are never sealed. A pending version has no committed content, so the
// backup leaves pending rows out. It matches BackupBlobs, so the staged summary
// compares equal with the manifest.
func stagingBlobRefs(ctx context.Context, pool pgQuerier, staging string) ([]backup.BlobRef, error) {
	rows, err := statementOf("SELECT content_key, size, md5, sealed FROM "+stagingTable(staging, "state_versions")+
		" WHERE content_key <> '' AND status = 'finalized' UNION ALL SELECT blob_key AS content_key, blob_size AS size, "+
		"blob_md5 AS md5, FALSE AS sealed FROM "+stagingTable(staging, "checkpoints")+
		" UNION ALL SELECT blob_key AS content_key, size AS size, "+
		"md5 AS md5, FALSE AS sealed FROM "+stagingTable(staging, "update_journal")+
		" UNION ALL SELECT 'namespaces/' || namespace_id || '/item-keys/' || id || '/v' || blob_version::text "+
		"|| '-' || blob_attempt AS content_key, blob_size AS size, blob_md5 AS md5, FALSE AS sealed FROM "+
		stagingTable(staging, "item_keys")+" WHERE shredded_at_ms = 0"+
		" ORDER BY content_key").query(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("read staged blob references: %w", err)
	}

	defer rows.Close()

	out := []backup.BlobRef{}

	for rows.Next() {
		var (
			key    string
			size   int64
			raw    []byte
			sealed bool
		)

		if err := rows.Scan(&key, &size, &raw, &sealed); err != nil {
			return nil, fmt.Errorf("read staged blob references: %w", err)
		}

		if len(raw) != pgMD5Len {
			return nil, fmt.Errorf(
				"staged state version with key %q has an MD5 of %d bytes: %w",
				key,
				len(raw),
				backup.ErrCorrupt,
			)
		}

		var sum [pgMD5Len]byte

		copy(sum[:], raw)
		out = append(out, backup.BlobRef{MD5: sum, Key: key, Size: size, Sealed: sealed})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read staged blob references: %w", err)
	}

	return out, nil
}

// checkStagedBlobData compares the blobs that the staged data names with the
// manifest: the references must match, and every blob that the staged data
// names without a check value must be one that the manifest lists as not
// copied.
func checkStagedBlobData(staged, want backup.Summary) error {
	if err := checkStagedBlobRefs(staged.Blobs, want.Blobs); err != nil {
		return err
	}

	if err := backup.CheckUnverified(staged.Unverified, want.Unverified); err != nil {
		return fmt.Errorf("staged backup: %w", err)
	}

	return nil
}

// checkStagedBlobRefs compares the blob references of the staged data with the
// manifest: the staged data must name exactly the keys of the manifest with
// the same sealed flags. Unsealed entries also match in size and checksum;
// sealed entries name sealed stored bytes in the manifest, so only the key
// and the flag match.
func checkStagedBlobRefs(staged, want []backup.BlobRef) error {
	byKey := func(a, b backup.BlobRef) int { return strings.Compare(a.Key, b.Key) }

	ordered := slices.Clone(staged)
	slices.SortFunc(ordered, byKey)

	wanted := slices.Clone(want)
	slices.SortFunc(wanted, byKey)

	same := func(a, b backup.BlobRef) bool {
		if a.Key != b.Key || a.Sealed != b.Sealed {
			return false
		}

		return a.Sealed || (a.Size == b.Size && a.MD5 == b.MD5)
	}

	if !slices.EqualFunc(ordered, wanted, same) {
		return fmt.Errorf(
			"staged backup names %d blob references, the manifest names %d: %w",
			len(ordered),
			len(wanted),
			backup.ErrCorrupt,
		)
	}

	return nil
}

// createSchema creates the schema name in a short transaction with the bounds
// of a schema change.
func (s *Store) createSchema(ctx context.Context, name string) error {
	return s.inLongTx(ctx, schemaBound(), defaultTx(), func(tx pgx.Tx) error {
		if _, err := statementOf("CREATE SCHEMA "+pgIdent(name)).exec(ctx, tx); err != nil {
			return fmt.Errorf("create schema: %w", err)
		}

		return nil
	})
}

// dropStagingSchema removes the staging schema with its tables and the
// control schema that its migration made. The name comes from
// newStagingSchema, never from the network; the prefix check keeps a
// programming error from dropping a live schema.
func (s *Store) dropStagingSchema(ctx context.Context, staging string) error {
	if !strings.HasPrefix(staging, stagingSchemaPrefix) {
		return fmt.Errorf("drop staging schema %q: %w", staging, backup.ErrCorrupt)
	}

	return s.inLongTx(ctx, schemaBound(), defaultTx(), func(tx pgx.Tx) error {
		if _, err := statementOf("DROP SCHEMA IF EXISTS "+pgIdent(staging)+" CASCADE").exec(ctx, tx); err != nil {
			return fmt.Errorf("drop staging schema: %w", err)
		}

		stmt := statementOf(
			"DROP SCHEMA IF EXISTS " + pgIdent(staging+"_control") + " CASCADE",
		)

		if _, err := stmt.exec(ctx, tx); err != nil {
			return fmt.Errorf("drop staging control schema: %w", err)
		}

		return nil
	})
}

// PeekPortableKey implements backup.KeyPeeker: it reads one data key of
// wrapperID from the secret_keys file of a portable backup (ADR 42).
func (s *Store) PeekPortableKey(
	ctx context.Context, open backup.PortableOpener, file backup.PortableFile, wrapperID string,
) (secret.WrappedKey, error) {
	return codec.PeekPortableSecretKey(ctx, open, file, wrapperID)
}

// PeekPortableInstallationKey implements backup.InstallationKeyPeeker: it
// reads one installation key of wrapperID from the installation_secret_keys
// file of a portable backup.
func (s *Store) PeekPortableInstallationKey(
	ctx context.Context, open backup.PortableOpener, file backup.PortableFile, wrapperID string,
) (secret.WrappedKey, error) {
	return codec.PeekPortableInstallationKey(ctx, open, file, wrapperID)
}

// VisitPortableItemKeys implements backup.KeyPeeker: it reads the item key
// records of a backup without loading it into the store.
func (s *Store) VisitPortableItemKeys(
	ctx context.Context, open backup.PortableOpener, files []backup.PortableFile, wrapperID string,
	visit func(ns namespace.ID, record secret.ItemKey),
) error {
	return codec.VisitPortableItemKeys(ctx, open, files, wrapperID, visit)
}

// schemaVersion returns the highest applied migration version.
func (s *Store) schemaVersion(ctx context.Context) (int, error) {
	var version int64

	const selectVersion = `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`

	if err := statementOf(selectVersion).queryRow(ctx, s.reads).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}

	return int(version), nil
}

// CreateBackup implements backup.Registry: it stores r as a running backup
// and reports ErrAlreadyExists when the ID is taken. A running row is work
// that a take of a blob delete lease must see, so the write of a running row
// takes the exclusive form of the lease lock before it, like the start of a
// backup. A row of any other state names no running work, so it needs no
// lock.
func (s *Store) CreateBackup(ctx context.Context, r backup.Record) error {
	if r.State != backup.StateRunning {
		return insertBackup(ctx, s.queries, r)
	}

	return s.inControlTx(ctx, func(q *db.Queries) error {
		// The exclusive form of the lease lock, before the insert of the
		// running row: a take that the lock ordered before this write sees
		// the row, and a later take waits for this write.
		if err := q.LockBlobDeleteLeaseExclusive(ctx, blobDeleteLockClass); err != nil {
			return fmt.Errorf("lock the blob delete leases: %w", err)
		}

		return insertBackup(ctx, q, r)
	})
}

// insertBackup stores r in the transaction of q and reports ErrAlreadyExists
// when the ID is taken.
func insertBackup(ctx context.Context, q *db.Queries, r backup.Record) error {
	n, err := q.CreateBackup(ctx, db.CreateBackupParams{
		ID:          r.ID.String(),
		State:       string(r.State),
		StartedAtMs: codec.Millis(r.StartedAt),
		EndedAtMs:   backupEndedAt(r.EndedAt),
		Target:      r.Target,
		Error:       r.Error,
	})
	if err != nil {
		return fmt.Errorf("insert backup: %w", err)
	}

	if n == 0 {
		return backupConflict(ctx, q, r.ID)
	}

	return nil
}

// StartBackup implements backup.Registry: it stores r as a running backup and
// starts the operation start in one transaction. It reports ErrAlreadyExists
// when the ID is taken, and ErrAlreadyRunning when the unique index on
// running backups refuses the row. A failed start changes nothing.
func (s *Store) StartBackup(ctx context.Context, r backup.Record, start durable.StartRequest) error {
	if err := checkBackupStart(r, start); err != nil {
		return err
	}

	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		// The exclusive form of the lease lock, before the insert of the
		// running row: a take that the lock ordered before this start sees
		// the row, and a later take waits for this start.
		if err := q.LockBlobDeleteLeaseExclusive(ctx, blobDeleteLockClass); err != nil {
			return fmt.Errorf("lock the blob delete leases: %w", err)
		}

		_, err := startBackupTx(ctx, q, r, start)

		return err
	})
}

// StartBackupClaimed implements backup.Registry: it starts backup r as
// StartBackup does, and claims the new operation for claim in the same
// transaction. It returns the claimed operation.
func (s *Store) StartBackupClaimed(
	ctx context.Context, r backup.Record, start durable.StartRequest, claim durable.StartClaim,
) (durable.Operation, error) {
	if err := claim.Validate(); err != nil {
		return durable.Operation{}, err
	}

	if err := checkBackupStart(r, start); err != nil {
		return durable.Operation{}, err
	}

	var op durable.Operation

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		// The exclusive form of the lease lock, before the insert of the
		// running row: a take that the lock ordered before this start sees
		// the row, and a later take waits for this start.
		if err := q.LockBlobDeleteLeaseExclusive(ctx, blobDeleteLockClass); err != nil {
			return fmt.Errorf("lock the blob delete leases: %w", err)
		}

		started, err := startBackupTx(ctx, q, r, start)
		if err != nil {
			return err
		}

		row, err := q.ClaimStartedDurableOperation(ctx, db.ClaimStartedDurableOperationParams{
			Owner: claim.Owner, LeaseMs: claim.Lease.Milliseconds(), ID: string(started.ID),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// The start created the operation in this transaction, so it is
			// pending: no row means that the claim cannot be taken.
			return fmt.Errorf("claim the started backup operation %s: %w", started.ID, durable.ErrClaimLost)
		}

		if err != nil {
			return fmt.Errorf("claim the started backup operation %s: %w", started.ID, translate(err))
		}

		op = operationFromRow(row, nil)

		return nil
	})
	if err != nil {
		return durable.Operation{}, err
	}

	return op, nil
}

// checkBackupStart checks the operation start of backup r before a start.
func checkBackupStart(r backup.Record, start durable.StartRequest) error {
	if err := start.Validate(); err != nil {
		return err
	}

	// Defense in depth: the service builds the request from the backup ID.
	// This check stays so that no caller can start the row of one backup
	// with the operation of another kind or key.
	if start.Key != backup.OperationKey(r.ID) || start.Kind != backup.OperationKind {
		return fmt.Errorf("start backup %s: operation %q of kind %q: %w",
			r.ID, start.Key, start.Kind, durable.ErrKeyConflict)
	}

	return nil
}

// startBackupTx stores r as a running backup and starts the operation start,
// in the transaction of q, and returns the new operation.
func startBackupTx(
	ctx context.Context, q *db.Queries, r backup.Record, start durable.StartRequest,
) (durable.Operation, error) {
	n, err := q.CreateBackup(ctx, db.CreateBackupParams{
		ID:          r.ID.String(),
		State:       string(backup.StateRunning),
		StartedAtMs: codec.Millis(r.StartedAt),
		EndedAtMs:   backupEndedAt(time.Time{}),
		Target:      r.Target,
		Error:       "",
	})
	if err != nil {
		return durable.Operation{}, fmt.Errorf("insert backup: %w", err)
	}

	if n == 0 {
		return durable.Operation{}, backupConflict(ctx, q, r.ID)
	}

	op, created, err := startOperation(ctx, q, start)
	if err != nil {
		return durable.Operation{}, err
	}

	if !created {
		// A new row needs a new operation: a taken key is a start of
		// another backup.
		return durable.Operation{}, fmt.Errorf("start backup operation %q: %w", start.Key, durable.ErrKeyConflict)
	}

	return op, nil
}

// FinishBackup checks the live fence f and records the step and end of
// the running backup id in one transaction. A failed end also writes its
// audit entry. A successful end must name the attempt recorded on the row.
// A missing row returns ErrNotFound, a finished row ErrNotRunning, and
// a stale fence the durable sentinel. A refusal changes nothing.
func (s *Store) FinishBackup(
	ctx context.Context,
	f durable.StepFence,
	id backup.ID,
	end backup.End,
) (backup.Record, error) {
	var out backup.Record

	finish := func(q *db.Queries) error {
		// The fence comes first: a stale claim changes nothing and learns
		// nothing about the row.
		if err := recordStep(ctx, q, f, nil); err != nil {
			return err
		}

		// Defense in depth: the fence checked above is live, but it must
		// belong to the operation of this backup. The service passes the
		// right fence; this check stays so that no caller can finish a row
		// under the claim of another operation.
		if err := ownsBackup(ctx, q, f, id); err != nil {
			return err
		}

		if err := checkFinishRow(ctx, q, id, end.State(), end.Attempt); err != nil {
			return err
		}

		rec, err := applyFinishBackup(ctx, q, id, db.FinishBackupParams{
			State:     string(end.State()),
			Error:     end.Failure.Text(),
			EndedAtMs: backupEndedAt(end.EndedAt),
			ID:        id.String(),
		})
		if err != nil {
			return err
		}

		out = rec

		return nil
	}

	// A good end writes no audit entry, so it does not wait for the lock of the
	// audit scope. The failed end and the sweep below take that lock first.
	// It excludes swapTx, which takes it before the swap lock. Taking a
	// shared swap lock first here would invert the order.
	run := func() error { return s.inMinimumTx(ctx, finish) }
	if end.State() == backup.StateFailed {
		run = func() error {
			return runServerAuditTx(ctx, s.inMinimumTx, func(tx serverAuditTx) error {
				if err := finish(tx.q); err != nil {
					return err
				}

				_, err := appendServerEntry(ctx, tx, backup.FailedEntry(id, end.EndedAt, end.Failure))

				return err
			})
		}
	}

	err := run()
	if err != nil {
		return backup.Record{}, err
	}

	return out, nil
}

// applyFinishBackup moves the running row id to the state of finish with
// the error text and the end time, and returns the finished row. A finish
// that changes nothing reports why through finishFailure.
func applyFinishBackup(
	ctx context.Context, q *db.Queries, id backup.ID, finish db.FinishBackupParams,
) (backup.Record, error) {
	n, err := q.FinishBackup(ctx, finish)
	if err != nil {
		return backup.Record{}, fmt.Errorf("finish backup: %w", err)
	}

	if n == 0 {
		return backup.Record{}, finishFailure(ctx, q, id)
	}

	row, err := q.GetBackup(ctx, id.String())
	if err != nil {
		return backup.Record{}, fmt.Errorf("select finished backup: %w", err)
	}

	return backupRecord(row)
}

// RecordBackupAttempt implements backup.Registry: it checks the fence f,
// records its step, stores attempt on the running backup id and appends
// entries, in one transaction. A fence that is not the live claim records nothing.
func (s *Store) RecordBackupAttempt(
	ctx context.Context, f durable.StepFence, id backup.ID, attempt string, entries []audit.Entry,
) error {
	// Defense in depth: the service passes valid entries; this check stays so
	// that no caller appends another entry with an attempt. It does not rely
	// on the service.
	if err := validServerEntries(entries); err != nil {
		return err
	}

	// An attempt with no entry does not take the lock of the audit log, so it
	// waits for no other writer.
	if len(entries) == 0 {
		return s.inMinimumTx(ctx, func(q *db.Queries) error { return recordAttempt(ctx, q, f, id, attempt) })
	}

	return runServerAuditTx(ctx, s.inMinimumTx, func(tx serverAuditTx) error {
		q := tx.q

		if err := recordAttempt(ctx, q, f, id, attempt); err != nil {
			return err
		}

		for i := range entries {
			if _, err := appendServerEntry(ctx, tx, entries[i]); err != nil {
				return err
			}
		}

		return nil
	})
}

// validServerEntries returns the error of the first entry that is not a valid
// entry of the installation.
func validServerEntries(entries []audit.Entry) error {
	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return err
		}
	}

	return nil
}

// recordAttempt checks the fence f, records its step and stores attempt on the
// running backup id, on the transaction of q.
func recordAttempt(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.ID, attempt string) error {
	// The fence comes first: a stale claim changes nothing and learns
	// nothing about the row.
	if err := recordStep(ctx, q, f, nil); err != nil {
		return err
	}

	// Defense in depth: the fence checked above is live, but it must
	// belong to the operation of this backup. The service passes the
	// right fence; this check stays so that no caller records a step of
	// one backup under the claim of another operation.
	if err := ownsBackup(ctx, q, f, id); err != nil {
		return err
	}

	if err := backup.ValidAttempt(attempt); err != nil {
		return err
	}

	if err := checkRecordRow(ctx, q, id, attempt); err != nil {
		return err
	}

	n, err := q.RecordBackupAttempt(ctx, db.RecordBackupAttemptParams{Attempt: attempt, ID: id.String()})
	if err != nil {
		return fmt.Errorf("set the attempt of backup %s: %w", id, err)
	}

	if n == 0 {
		return backup.ErrNotRunning
	}

	return nil
}

// checkFinishRow reads the backup row id for a finish when state is
// StateSucceeded, and compares attempt, the attempt of the manifest that the
// caller checked, with the attempt that the row records. A missing row
// reports backup.ErrNotFound, and a row that names another attempt reports
// durable.ErrClaimLost and stays running.
func checkFinishRow(ctx context.Context, q *db.Queries, id backup.ID, state backup.State, attempt string) error {
	// Defense in depth: the service checks the attempt of the manifest before
	// it calls the store, and the attempt compare below refuses an attempt that
	// the row does not record. This check stays so that a caller that skips the
	// service and a row with an unparsable attempt never reach a succeeded row.
	if state == backup.StateSucceeded {
		if err := backup.ValidAttempt(attempt); err != nil {
			return err
		}
	}

	row, err := q.GetBackup(ctx, id.String())
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return backup.ErrNotFound
		}

		return fmt.Errorf("select backup: %w", err)
	}

	// Defense in depth: the fence check of the caller already refused a claim
	// that another holder took over, and only a write step under a new live
	// claim can change the row attempt. This check stays so that the row can
	// never read succeeded on an attempt whose manifest the caller did not
	// check.
	if state == backup.StateSucceeded && row.Attempt != attempt {
		return durable.ErrClaimLost
	}

	return nil
}

// checkRecordRow reads the backup row id for a record of the write-step
// attempt and compares attempt with the attempt that the row records. A
// missing row reports backup.ErrNotFound, a row that is not running reports
// backup.ErrNotRunning, and a row that names another attempt reports
// durable.ErrClaimLost and keeps its attempt.
func checkRecordRow(ctx context.Context, q *db.Queries, id backup.ID, attempt string) error {
	row, err := q.GetBackup(ctx, id.String())
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return backup.ErrNotFound
		}

		return fmt.Errorf("select backup: %w", err)
	}

	if row.State != string(backup.StateRunning) {
		return backup.ErrNotRunning
	}

	// Defense in depth: the fence check of the caller already refused a claim
	// that another holder took, and only the write step of the live claim
	// reaches this point. This check stays so that a second record of
	// another attempt never overwrites the attempt that the row names.
	if row.Attempt != "" && row.Attempt != attempt {
		return durable.ErrClaimLost
	}

	return nil
}

// ownsBackup returns durable.ErrClaimLost unless the operation of f is the
// operation that runs backup id.
func ownsBackup(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.ID) error {
	op, err := q.GetDurableOperation(ctx, string(f.Operation))
	if err != nil {
		return fmt.Errorf("select operation of the fence: %w", err)
	}

	if op.Kind != string(backup.OperationKind) || op.StartKey != backup.OperationKey(id) {
		return durable.ErrClaimLost
	}

	return nil
}

// finishFailure reports why FinishBackup changed nothing: ErrNotFound when id
// does not exist, ErrNotRunning when the row is not running.
func finishFailure(ctx context.Context, q *db.Queries, id backup.ID) error {
	if _, err := q.GetBackup(ctx, id.String()); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return backup.ErrNotFound
		}

		return fmt.Errorf("select backup: %w", err)
	}

	return backup.ErrNotRunning
}

// GetBackup implements backup.Registry: it returns the backup row id, or
// ErrNotFound.
func (s *Store) GetBackup(ctx context.Context, id backup.ID) (backup.Record, error) {
	row, err := s.queries.GetBackup(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return backup.Record{}, backup.ErrNotFound
	}

	if err != nil {
		return backup.Record{}, fmt.Errorf("select backup: %w", err)
	}

	return backupRecord(row)
}

// GetBackupStatus implements backup.Registry: the backup row and the claim
// expiries of its operation, read in one statement.
func (s *Store) GetBackupStatus(ctx context.Context, id backup.ID) (backup.Record, durable.ExpiryCounts, error) {
	row, err := s.queries.GetBackupStatus(ctx, db.GetBackupStatusParams{
		Prefix: backup.OperationKeyPrefix,
		Kind:   string(backup.OperationKind),
		ID:     id.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return backup.Record{}, durable.ExpiryCounts{}, backup.ErrNotFound
	}
	if err != nil {
		return backup.Record{}, durable.ExpiryCounts{}, fmt.Errorf("select backup status: %w", err)
	}
	record, err := backupRecord(row.Backup)
	if err != nil {
		return backup.Record{}, durable.ExpiryCounts{}, err
	}
	return record, durable.ExpiryCounts{
		Expiries: int(row.ExpiryCount), Living: int(row.LivingExpiryCount),
	}, nil
}

// ListBackups implements backup.Registry: every backup row, newest first.
func (s *Store) ListBackups(ctx context.Context) ([]backup.Record, error) {
	rows, err := s.queries.ListBackups(ctx)
	if err != nil {
		return nil, fmt.Errorf("select backups: %w", err)
	}

	out := make([]backup.Record, 0, len(rows))
	for _, row := range rows {
		rec, err := backupRecord(row)
		if err != nil {
			return nil, err
		}

		out = append(out, rec)
	}

	return out, nil
}

// FailEndedBackups implements backup.Registry: it marks failed each running
// row whose operation ended failed or canceled, and appends the audit entry of
// each in the same transaction. The first read is outside the write, because a
// caller that waits for a backup asks often and most calls find nothing. The
// write checks each row again.
func (s *Store) FailEndedBackups(ctx context.Context, endedAt time.Time) ([]backup.ID, error) {
	ended := db.ListEndedBackupsParams{Prefix: backup.OperationKeyPrefix, Kind: string(backup.OperationKind)}

	waiting, err := s.queries.ListEndedBackups(ctx, ended)
	if err != nil {
		return nil, fmt.Errorf("list ended backups: %w", err)
	}

	if len(waiting) == 0 {
		if minErr := s.inMinimumTx(ctx, func(*db.Queries) error { return nil }); minErr != nil {
			return nil, fmt.Errorf("fail ended backups: %w", minErr)
		}

		return nil, nil
	}

	var failed []backup.ID

	err = runServerAuditTx(ctx, s.inMinimumTx, func(tx serverAuditTx) error {
		ids, listErr := tx.q.ListEndedBackups(ctx, ended)
		if listErr != nil {
			return fmt.Errorf("list ended backups: %w", listErr)
		}

		var endErr error

		failed, endErr = failEndedRows(ctx, tx, ids, endedAt)

		return endErr
	})
	if err != nil {
		return nil, fmt.Errorf("fail ended backups: %w", err)
	}

	return failed, nil
}

// failEndedRows ends each running row of ids as failed and appends its audit
// entry. It returns the IDs of the rows that it changed.
func failEndedRows(ctx context.Context, tx serverAuditTx, ids []string, endedAt time.Time) ([]backup.ID, error) {
	failure := backup.StoppedFailure()
	failed := make([]backup.ID, 0, len(ids))

	for _, id := range ids {
		n, err := tx.q.FinishBackup(ctx, db.FinishBackupParams{
			State: string(backup.StateFailed), Error: failure.Text(), EndedAtMs: backupEndedAt(endedAt), ID: id,
		})
		if err != nil {
			return nil, fmt.Errorf("finish backup: %w", err)
		}

		if n == 0 {
			continue
		}

		if _, err := appendServerEntry(ctx, tx, backup.FailedEntry(backup.ID(id), endedAt, failure)); err != nil {
			return nil, err
		}

		failed = append(failed, backup.ID(id))
	}

	return failed, nil
}

// LastGoodBackup implements backup.Registry.
func (s *Store) LastGoodBackup(ctx context.Context) (time.Time, error) {
	at, err := s.queries.LastGoodBackup(
		ctx,
		db.LastGoodBackupParams{Prefix: backup.OperationKeyPrefix, Kind: string(backup.OperationKind)},
	)
	if err != nil {
		return time.Time{}, fmt.Errorf("select the last good backup: %w", err)
	}

	if at == 0 {
		return time.Time{}, nil
	}

	return codec.FromMillis(at), nil
}

// backupRecord converts a backup row into a domain record. A NULL end time
// reads as the zero time: the backup still runs. An attempt that is not
// empty must pass the shared allowlist, or the row is corrupt.
func backupRecord(row db.Backup) (backup.Record, error) {
	var endedAtMs int64

	if row.EndedAtMs.Valid {
		endedAtMs = row.EndedAtMs.Int64
	}

	return codec.FromBackupRow(codec.BackupRow{
		ID:          row.ID,
		State:       row.State,
		Target:      row.Target,
		Error:       row.Error,
		Attempt:     row.Attempt,
		StartedAtMs: row.StartedAtMs,
		EndedAtMs:   endedAtMs,
	})
}

// backupEndedAt encodes the end time for the backups table: the zero time is
// NULL, meaning the backup still runs.
func backupEndedAt(endedAt time.Time) pgtype.Int8 {
	if endedAt.IsZero() {
		return pgtype.Int8{Int64: 0, Valid: false}
	}

	return pgtype.Int8{Int64: codec.Millis(endedAt), Valid: true}
}

// SchemaTables implements backup.Inspector: it reads the table catalog of
// the live and the control schemas, so a table missing from backup.Tables
// and backup.ControlTables fails the conformance suite. Bookkeeping
// (schema_migrations, and audit_chain_state, the chain state of this
// installation) is not data and stays out.
func (s *Store) SchemaTables(ctx context.Context) ([]string, error) {
	rows, err := statementOf(`SELECT table_name FROM information_schema.tables`+
		` WHERE table_schema IN (current_schema(), current_schema() || '_control')`+
		` AND table_type = 'BASE TABLE'`+
		` AND table_name NOT IN ('schema_migrations', 'audit_chain_state') ORDER BY table_name`).query(ctx, s.reads)
	if err != nil {
		return nil, fmt.Errorf("select schema tables: %w", err)
	}

	defer rows.Close()

	var out []string

	for rows.Next() {
		var table string

		if err := rows.Scan(&table); err != nil {
			return nil, fmt.Errorf("scan schema table: %w", err)
		}

		out = append(out, table)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read schema tables: %w", err)
	}

	return out, nil
}

// backupConflict answers why an insert of a backup row wrote no row: the ID
// is taken (ErrAlreadyExists), or the unique index on running backups refused
// a second running backup (ErrAlreadyRunning).
func backupConflict(ctx context.Context, q *db.Queries, id backup.ID) error {
	_, err := q.GetBackup(ctx, id.String())
	if err == nil {
		return backup.ErrAlreadyExists
	}

	if errors.Is(err, pgx.ErrNoRows) {
		return backup.ErrAlreadyRunning
	}

	return fmt.Errorf("select backup: %w", err)
}

// checkStagedFeatureRows checks the rows of the staged features that have rules
// of their own: the drift results, the change orders, the unit settings, the registry, the Git host connections,
// the notification sinks, the triggers, the self-service blueprints and requests, the trust rules, the
// break-glass reviews, the sweep targets and the sweeps.
func checkStagedFeatureRows(ctx context.Context, pool db.DBTX, staging string, restoreAt time.Time) error {
	if err := checkStagedDriftAndChangeOrders(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedJobsAndHolds(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedUnitSettings(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedRegistry(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedGitHost(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedSinks(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedNotifications(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedTriggers(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedSelfService(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedTrustAndAgentRecords(ctx, pool, staging, restoreAt); err != nil {
		return err
	}

	if err := checkStagedBreakGlassAndUnmanaged(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedShredsAndForgeLinks(ctx, pool, staging)
}

// checkStagedShredsAndForgeLinks checks the staged records of the purges and
// the redactions, and the staged links to a Git host.
func checkStagedShredsAndForgeLinks(ctx context.Context, pool db.DBTX, staging string) error {
	if err := checkStagedShreds(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedForgeLinks(ctx, pool, staging)
}

// checkStagedTrustAndAgentRecords checks the rows of the staged trust rules,
// of the agent records and their sponsors, and of the probe ledger.
func checkStagedTrustAndAgentRecords(
	ctx context.Context, pool pgQuerier, staging string, restoreAt time.Time,
) error {
	if err := checkStagedTrustRules(ctx, pool, staging, restoreAt); err != nil {
		return err
	}

	if err := checkStagedAgentRecords(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedProbeUsage(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedAgentKey(ctx, pool, staging)
}

// checkStagedBreakGlassAndUnmanaged checks the rows of the staged break-glass
// reviews and of the unmanaged resource sweeps.
func checkStagedBreakGlassAndUnmanaged(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedBreakGlassReviews(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedUnmanaged(ctx, pool, staging)
}

// pgCopyRemoteRunTables lists the columns of the tables of the remote runs and their
// configuration versions, in the order of backup.Tables.
func pgCopyRemoteRunTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "configuration_versions",
			columns: []string{
				"id", pgColWorkspaceID, pgColCreatedBy, pgColCreatedAtMs, "speculative", pgColState, "upload_digest",
				"upload_expires_at_ms", "uploaded_at_ms", "body_mac", "file_set", pgColReason,
			},
			orderBy: []string{"id"},
		},
		{
			table: "remote_runs",
			columns: []string{
				"id", pgColWorkspaceID, "configuration_version_id", pgColCreatedBy, pgColCreatedAtMs, "message",
				"end_state", pgColReason, pgColEndedAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: "file_sets",
			columns: []string{
				pgColNamespaceID, pgColTool, pgColUnitID, pgColItem, "manifest", "tar_size",
				"item_key_id", pgColCreatedBy, pgColCreatedAtMs, "tar_blob", pgColStoredSize, pgColStoredMD5,
				"redacted_at_ms",
			},
			orderBy: []string{pgColNamespaceID, pgColTool, pgColUnitID, pgColItem},
		},
	}
}

func pgProbeUsage() pgCopyTable {
	return pgCopyTable{
		table: "agent_probe_usage",
		columns: []string{
			pgColProbeID, "check_name", pgColAttempt, "origin", "model", "provider_request_id",
			"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", pgColRecordedAtMs,
		},
		orderBy: []string{pgColProbeID, "check_name", pgColAttempt},
	}
}

const (
	pgColCreatorID = "creator_id"
	pgColRuleID    = "rule_id"
)
