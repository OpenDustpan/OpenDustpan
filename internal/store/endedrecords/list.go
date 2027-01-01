package endedrecords

import "opendustpan.org/opendustpan/pkg/backup"

// Reasons that more than one row uses.
const (
	reasonData    = "The row describes an object of the backup. It gives no access and starts nothing."
	reasonMember  = "A grant on the old collection reaches the stack or the workspace again."
	reasonPrivate = "A connection can reach an address again that a person took off the list."
	reasonGate    = "A gate from after the backup is gone, and a person taken off a rule can approve again."
	reasonOwner   = "A person who was taken off the owners can approve as an owner again."
	reasonPurged  = "A deleted but unpurged unit comes back with its grants."
	reasonProfile = "A deleted profile comes back with its secrets, and the grants on it work again."
	reasonPast    = "The row describes the past, so it grants nothing and starts nothing."
	reasonAccess  = "A restore that replaces the access tables takes the row of the backup."
	reasonCounter = "The row counts or marks a position, and no person ends it."
	reasonLastUse = "The column holds a last use and no end."
	reasonContent = "The swap applies the live redactions again and shreds the item keys."
	reasonSends   = "The server sends the old secret again after a restore."
	reasonStops   = "A lock or a freeze from after the backup is gone, so the work that it stopped can start again."
)

// namespaceEndings are the rows of the namespaces, their rules and the blobs.
func namespaceEndings() []Record {
	return []Record{
		// No route deletes a namespace. The columns hold settings that a person can
		// make stricter.
		ended(
			"namespaces",
			EndOpen,
			"Overrides are on again, the outputs of new units are shared again, and the old source filter applies.",
			"allow_forced_writes",
			"allow_unlocked_writes",
			"output_sharing_default",
			"source_filter",
		),
		ended("collections", EndOpen, reasonMember),
		ended("collection_members", EndOpen, reasonMember),
		ended(
			"placement_rules",
			EndOpen,
			"A new stack or workspace gets the collection of a deleted rule, with its grants.",
		),
		ended("proxy_rule_sets", EndOpen, "A job can send a request again that a person stopped."),
		ended("agent_egress_allowlist", EndOpen, reasonPrivate),
		ended("agent_egress_allowlist_hosts", EndOpen, reasonPrivate),
		ended("agent_egress_allowlist_rules", EndOpen, reasonPrivate),
		ended("settings", EndOpen, "An address that a person took off an IP allowlist can use the API again."),
		ended("settings_state", EndBackup, reasonCounter),
		ended(backup.TableOutputSharingRules, EndGuide, "A deleted rule shares the outputs again."),
		ended(backup.TableOutputSharingRuleOutputs, EndGuide, "An output that a rule names no longer is shared again."),
		ended("gate_objects", EndOpen, reasonGate),
		ended("gate_references", EndOpen, reasonGate),
		ended("gate_records", EndBackup, reasonPast),
		ended("blob_purges", EndBackup, "A work list: the sweep deletes the blobs of a purged unit by itself."),
		ended("quota_keys", EndBackup, reasonCounter),
		ended(
			"quota_reservations",
			EndBackup,
			"No code of the server makes a reservation yet. A row only holds capacity.",
			"state",
			"ends_at_ms",
		),
		ended("quota_reservation_keys", EndBackup, reasonCounter),
		ended("quota_requests", EndBackup, reasonPast),
		ended(
			"self_service_blueprints",
			EndBackup,
			"The row is a draft. Nobody can use it before a person publishes it.",
		),
		ended(
			"self_service_blueprint_versions",
			EndOpen,
			"A retired version of a blueprint can be used again.",
			"retired",
		),
		ended("self_service_requests", EndOpen, "A canceled or finished self-service request comes back."),
		ended("self_service_revisions", EndOpen,
			"A canceled or rejected revision of a self-service request can run again.", "state"),
		ended("saved_views", EndBackup, "A view holds a filter and gives no access."),
		ended("break_glass_reviews", EndBackup, "No service of the server reads a review yet.",
			"state"),
	}
}

// unitEndings are the rows of the stacks, the workspaces and their history.
func unitEndings() []Record {
	return []Record{
		ended("stacks", EndOpen, reasonPurged, "deleted_at_ms", "deleted_name"),
		ended("stack_tags", EndOpen, reasonPurged),
		ended("updates", EndOpen, reasonPurged, "ended_at_ms", "journal_closed"),
		ended("checkpoints", EndOpen, reasonPurged),
		ended("checkpoint_supersedes", EndBackup, reasonPast),
		ended("update_events", EndOpen, reasonPurged),
		ended("update_journal", EndOpen, reasonPurged),
		ended("update_journal_sequences", EndBackup, reasonCounter),
		ended("update_journal_refusals", EndBackup, reasonPast),
		ended(
			"configuration_versions",
			EndBackup,
			"A version of a remote configuration comes back. The restore ends its upload window, so no upload continues.",
			"state",
		),
		ended("remote_runs", EndOpen,
			"A remote run that ended after the backup can be open again. No step of the swap ends it.",
			"end_state", "ended_at_ms"),
		carried("file_sets", CarryShreds, reasonContent, "redacted_at_ms"),
		ended("workspaces", EndOpen, reasonPurged, "deleted_at_ms", "deleted_name"),
		ended("workspaces", EndOpen, "An override of the writes that a person turned off after the backup is on again.",
			"allow_forced_writes", "allow_unlocked_writes"),
		ended("state_versions", EndOpen, reasonPurged),
		ended("workspace_blame_cursors", EndBackup, reasonCounter),
		ended("workspace_blame_items", EndOpen, reasonPurged),
		ended("workspace_resource_changes", EndOpen, reasonPurged),
		ended("inventory", EndOpen, reasonPurged),
		ended(
			"inventory_labels",
			EndOpen,
			"An old label applies, so a gate or a limit on the new label does not match.",
		),
		ended("inventory_deleted", EndOpen, reasonPurged, "deleted_at_ms"),
		ended("inventory_change_heads", EndBackup, reasonCounter),
		ended("inventory_changes", EndOpen, reasonPurged),
		ended("object_context", EndOpen, reasonOwner, "resource_deleted_at_ms"),
		ended("object_context_owners", EndOpen, reasonOwner),
		ended("imports", EndBackup, "No service of the server reads or continues an import yet.",
			"state", "ended_at_ms"),
		ended("imports_purged", EndBackup, reasonPast),
		ended("import_units", EndBackup, "No service of the server reads or continues an import yet.", "state"),
		ended("import_ledger", EndBackup, reasonPast),
		ended("import_upload_commits", EndBackup, reasonPast),
		ended("manual_locks", EndOpen, reasonStops),
		ended("drift_results", EndBackup, reasonPast),
		ended("unit_settings", EndOpen,
			"The next job can use the old repository, steps and delivery, so replaced code can run again."),
		ended("collection_defaults", EndBackup, "The old defaults of a collection apply. A person starts each job."),
		ended("unit_defaults", EndOpen, "The next job that names no pool can run in the old default pool."),
		ended("unmanaged_targets", EndOpen, "A target that a person disabled or deleted after the backup is on again.",
			"enabled"),
		ended("unmanaged_scans", EndOpen,
			"A search that ended after the backup is open again. No service starts or cancels a search yet.",
			"ended_at_ms"),
	}
}

// jobEndings are the rows of the runners, the jobs and what starts them.
func jobEndings() []Record {
	return []Record{
		ended(
			"runner_pools",
			EndOpen,
			"A deleted pool is back with its old settings. Its runners and join tokens stay ended.",
		),
		ended("runner_pool_proxy_settings", EndOpen, reasonSends),
		carried(
			"runner_join_tokens",
			CarryRunners,
			"A used or revoked token must not join a runner, except after a restore into an empty installation.",
			"used_at_ms",
			"used_by",
			"revoked_at_ms",
		),
		carried(
			"runners",
			CarryRunners,
			"A retired or drained runner must not get a job, except after a restore into an empty installation.",
			"retired_at_ms",
			"draining",
		),
		carried("change_holds", CarryHolds, "The live hold replaces the same hold in the backup, including its end.",
			"ended_at_ms", "ended_by"),
		ended("job_unstored_states", EndBackup, "A recovery file holds state from a job and grants no access."),
		ended("jobs", EndOpen, "A job that somebody canceled after the backup waits for a runner again.", "state"),
		ended(
			"job_freezes",
			EndOpen,
			reasonStops,
			"ended_by",
			"ends_at_ms",
		),
		carried("job_plans", CarryShreds, reasonContent),
		carried("job_logs", CarryShreds, reasonContent),
		carried("job_log_chunks", CarryShreds, reasonContent),
		ended("triggers", EndGuide, "A disabled or deleted trigger is on again, and a person can fire it.", "enabled"),
		ended(
			"change_orders",
			EndBackup,
			"A closed order is open again, but the server applies no change order.",
			"state",
			"closed_by_id",
			"closed_by_subject",
			"closed_by_kind",
			"closed_at_ms",
		),
		ended("change_order_units", EndBackup, "A unit of a change order goes on only with its change order."),
		ended("git_host_connections", EndOpen, "A job can read the repository of a deleted connection again."),
	}
}

// secretEndings are the rows of the keys, the secrets and the content that a
// person can destroy.
func secretEndings() []Record {
	return []Record{
		carried("secret_keys", CarryShreds, "The swap purges the data key of a purged unit again."),
		carried("item_keys", CarryShreds, reasonContent, "shredded_at_ms"),
		carried("redactions", CarryShreds, reasonContent, "redacted_at_ms"),
		carried("redaction_targets", CarryShreds, reasonContent, "state"),
		carried("tombstones", CarryShreds,
			"A purge record stays across the swap, and a restore applies each purge again."),
		carried("tombstone_targets", CarryShreds,
			"The swap keeps the live records of a purge; a live target is pending again to delete the restored blobs.",
			"state"),
		carried("issuer_keys", CarryIssuerKeys,
			"Only an empty installation trusts the signing keys of the backup.",
			"state", "retired_at_ms", "deleted_at_ms"),
		ended("issuer_settings", EndOpen, "The server signs tokens with the old subject and the old limits again."),
		ended("registry_releases", EndOpen, "A revoked or retracted release is published again.", "release_state"),
		ended("registry_keys", EndOpen, "A key that a person deleted after the backup is trusted again."),
		ended("profiles", EndOpen, reasonProfile, "deleted_at_ms"),
		ended("profile_revisions", EndOpen, reasonProfile),
		ended("profile_references", EndBackup, reasonData),
		ended("profile_tags", EndOpen, "A tag that a person moved or deleted opens the old revision again."),
		ended("profile_labels", EndBackup, reasonData),
		carried("profile_retractions", CarryRetractions,
			"The swap keeps a matching revision retracted even if its number changed.",
			"retracted_by", "retracted_at_ms"),
		ended("profile_revision_units", EndOpen, reasonProfile),
		ended("profile_attachments", EndOpen, "A deleted attachment of a profile comes back."),
		ended("agent_probe_usage", EndBackup, reasonCounter),
		ended("agent_secret_items", EndOpen, reasonSends, "last_used_at_ms"),
		ended("agent_secret_refs", EndOpen, reasonSends),
		ended("agent_connection_current", EndOpen, reasonSends),
	}
}

// noticeEndings are the rows of the notifications and the audit log.
func noticeEndings() []Record {
	return []Record{
		ended("notification_sinks", EndOpen, "A sink that a person deleted after the backup gets notifications again."),
		ended("notification_sink_secrets", EndOpen, reasonSends),
		ended("notification_sink_refs", EndOpen, reasonSends),
		ended("notification_subscriptions", EndOpen, "A subscription that ended after the backup sends again.",
			"state"),
		carried("notification_deliveries", CarryNotifications,
			"A delivery that waited must not go out a second time.", "state"),
		ended("notifications", EndBackup, "The swap moves the cursor past each one, so the server sends none again."),
		ended("notification_sequences", EndBackup, reasonCounter),
		ended("notification_cursors", EndBackup, "The swap moves each cursor to the last notification of the backup."),
		ended("audit_entries", EndBackup, reasonPast),
		ended(
			"audit_sink_cursors",
			EndBackup,
			"The server can send an audit entry to a sink again. No person ended it.",
		),
		ended("audit_sink_leases", EndBackup, "The swap deletes every lease."),
	}
}

// accessEndings are the rows of backup.AccessTables and of the removals of members.
func accessEndings() []Record {
	return []Record{
		ended(backup.TablePrincipals, EndAccess, reasonAccess, "deleted_at_ms", "disabled_at_ms"),
		ended(backup.TablePrincipalGroups, EndAccess, reasonAccess, "deleted_at_ms", "closed_to_identity_provider"),
		ended(backup.TableGroupMembers, EndAccess, reasonAccess, "state", "suspended_at_ms", "removed_at_ms"),
		ended(backup.TableGroupMappings, EndAccess, reasonAccess),
		ended("member_removal_alerts", EndBackup, reasonPast),
		ended("member_removals", EndBackup, reasonPast, "removed"),
		ended(backup.TableTempAdmins, EndAccess, reasonAccess, "ended_at_ms"),
		ended(backup.TableAccessTokens, EndAccess, reasonAccess, "revoked_at_ms", "disabled_at_ms"),
		ended(backup.TableAccessTokens, EndAccess, reasonLastUse, "last_used_at_ms"),
		carried(backup.TableSessions, CarrySessions, "A session from before a restore must not work after it.",
			"ended_at_ms"),
		ended(backup.TableOIDCProviders, EndAccess, reasonAccess),
		ended(backup.TableInstallationSecretKeys, EndAccess, reasonAccess),
		ended(backup.TableSignInProviders, EndAccess, reasonAccess, "enabled"),
		ended(backup.TableRoles, EndAccess, reasonAccess, "deleted_at_ms"),
		ended(backup.TableGrants, EndAccess, reasonAccess, "revoked_at_ms", "revoked_by"),
		ended(backup.TableAccessTokenPolicy, EndAccess, reasonAccess),
		ended(backup.TableSessionPolicy, EndAccess, reasonAccess),
		ended(backup.TablePersonPreferences, EndAccess, reasonAccess),
		ended(backup.TableForgeAccountLinks, EndAccess, reasonAccess),
		ended(backup.TableForgeLinkRequests, EndAccess, reasonAccess, "used_at_ms"),
		ended(backup.TableFirstAdministrator, EndAccess, reasonAccess),
		ended(backup.TableLocalUsers, EndAccess, reasonAccess),
		ended(backup.TableSessionGenerations, EndAccess, reasonAccess),
		ended(backup.TablePasskeys, EndAccess, reasonAccess, "suspended_at_ms"),
		ended(backup.TablePasskeys, EndAccess, reasonLastUse, "last_used_at_ms"),
		carried(backup.TableTOTPFactors, CarryTOTPLocks, "A locked or disabled factor must stay off.", "disabled"),
		ended(backup.TableTOTPFactors, EndAccess, "A factor that a person deleted after the backup comes back."),
		ended(backup.TableGitHostAppRegistrations, EndAccess, reasonAccess, "old_event_secret_ends_at_ms"),
		ended(backup.TableGitHostInstallations, EndAccess, reasonAccess),
		ended(backup.TableTrustRules, EndAccess, reasonAccess),
		ended(backup.TableTrustBundles, EndAccess, reasonAccess),
		ended(backup.TableTrustBundleVersions, EndAccess, reasonAccess, "overlap_ends_at_ms"),
		ended(backup.TableAgentRecord, EndAccess, reasonAccess),
		ended(backup.TableAgentSponsor, EndAccess, reasonAccess),
		ended(backup.TablePreviewExemptions, EndAccess, reasonAccess, "revoked_at_ms"),
		ended(backup.TableServiceClassificationRules, EndAccess, reasonAccess),
		ended(backup.TableExternalPrincipals, EndAccess, reasonAccess),
		ended(backup.TableAgentHMACKey, EndAccess,
			"No route changes or deletes the key. It must come with the installation key."),
	}
}
