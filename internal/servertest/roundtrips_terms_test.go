package servertest_test

import (
	"testing"
)

// tripTerm is one named part of a count of round trips. A negative number
// takes round trips off the count.
type tripTerm struct {
	name  string
	trips int
}

// tripTotal returns the sum of the terms.
func tripTotal(terms []tripTerm) int {
	total := 0
	for _, term := range terms {
		total += term.trips
	}

	return total
}

// The dev strip saves two reads of change_holds. One check of the
// staged rows and four statements to merge the holds add five trips.
// To audit holds owned by the restored namespace, openOwnedHolds
// reads the search path, selects the live schema and restores the
// path afterwards. The scan reads one empty page at both sizes.
const changeHoldRestoreTrips = -2 + 1 + 4 + 3 + 1

// restoreTerms returns the parts of the fixed part of restoreModel, sorted by
// name. The comment of a term gives the reason for it. A term that another
// count uses too takes its value from a constant, and the constant has the
// reason. Each term stands alone, so that two changes that each add a term
// conflict only when the terms are neighbors.
func restoreTerms() []tripTerm {
	return append(append(restoreTerms1(), restoreTerms2()...), restoreTerms3()...)
}

func restoreTerms1() []tripTerm {
	return []tripTerm{
		// Each of the two scans for active jobs reads one page in a read
		// transaction. This fixture has no jobs, so no extra page is needed.
		{"activeJobScan", 2 * 3},
		// The change in the fixed part for the seven tables of the agent connection together:
		// agent_secret_items, agent_connection_current, agent_secret_refs,
		// agent_egress_allowlist, agent_egress_allowlist_hosts and agent_egress_allowlist_rules,
		// which are in Tables, and the emptied agent_connection_pending.
		//
		// The measured runs of the restore with the seven tables hold 13 round trips fewer than
		// the model gave, at both sizes, so the count does not grow with the units: the restore
		// made 1722 round trips at 3 stacks and 3 workspaces, where the model gave 1735, and 1857
		// at 30 stacks and 30 workspaces, where the model gave 1870. A backup matched the model
		// at 932 round trips. No run measured one table alone, so the term holds only the sum.
		{"agentConnectionTables", -13},
		// The installation key adds eight fixed restore trips at both sizes.
		{"agentHMACKey", 8},
		// This term removes the extra trip that perOther counts for agent_probes. The portable export
		// reads its columns once. The restore leaves the table empty, so the swap neither deletes
		// nor copies its rows. A failed swap does not repeat the column check.
		{"agentProbeTable", -1},
		// The change in the fixed part for audit_signing_keys, bootstrap_tokens and
		// bootstrap_token_hashing, the record that each start compares its signing key and its
		// admin tokens with. They are control tables in the control schema, which a swap does not
		// replace. So a restore copies no row of them and makes only the column check: 1 round
		// trip for each table, where perOther gives 2.
		{"agreementTable", -3},
		{"attemptClaim", attemptClaimTrips},
		// The number of round trips that the waits for the blob deleters add to a restore. The
		// restore takes the exclusive lock of the blob delete leases two times and counts the
		// live leases one time: 3 statements. The table of the leases is now a control table that
		// a restore keeps, so it costs 3 round trips: the column check, one delete and one copy.
		// That is 1 more than the 2 of perOther, so the model adds 1.
		{"blobDeleteLease", 3 + 1},
		// The change in the fixed part for registry_blob_holds, the table of the holds on the
		// content blobs of the registry. A backup holds none of its rows, and the restore only
		// reads it for its column check, 1 round trip, where perOther gives 2.
		{"blobHoldTable", -1},
		// The number of round trips of the check of the working break-glass accounts in the swap
		// step: the read of the clock of the store, the count of the live data before the swap
		// and the count after it, and the list of the namespaces that hold a break-glass account
		// on the live and on the staged side, once for each restore. The runs of this test seed
		// no break-glass account of a namespace, so the lists answer no namespace and no
		// per-namespace count runs. Each namespace with a break-glass account would add 2 round
		// trips, one count on each side. The count of this term is fixed: it does not grow with
		// the units or the tables.
		{"breakGlassFloor", 5},
		// The change in the fixed part for gate_break_glass_passes, the emptied table of the
		// break-glass passes of gates in error. The restore only reads it for its column check, 1
		// round trip, and perOther gives 2, so the fixed part takes 1 off.
		{"breakGlassPassTable", -1},
		// The number of round trips of the check for break-glass accounts with a local password
		// in the swap step: the query CountBreakGlassWithPassword runs once for each restore,
		// after the swap. The count is fixed: it does not grow with the units or the tables.
		{"breakGlassPassword", 1},
		// The number of round trips that the restore of the table break_glass_reviews makes fewer
		// than perTable gives. The measured run makes 6 round trips for that table, not 7, at 3
		// and at 30 units, so the difference does not grow with the units.
		{"breakGlassReview", -1},
		{"changeHoldTable", changeHoldRestoreTrips},
		// The change in the fixed part for the tables change_orders and change_order_units, which
		// are in Tables. The dev strip counts no rows in them, so each costs 2 round trips fewer
		// than a table in the model, 4 fewer in all. The check of the staged change orders reads
		// the staged units and the staged change orders, one query each, 2 more in all. The runs
		// save no change order, so the tables are empty. The count does not grow with the units.
		{"changeOrderTables", -2*2 + 2},
		// The number of round trips that the checkpoint_supersedes table takes off the model. The
		// restore makes 5 round trips for the table, 2 fewer than the cost of a table in the
		// model: the dev strip does not count its rows, because it counts only the tables of the
		// dev classes, so the counts of the strip and of the swap check are absent. The other
		// statements are the two column checks and the export read of the backup, the column read
		// before the staging load, and the row count of the staged table. The run saves no mark, so
		// the table is empty.
		{"checkpointSupersedes", 5 - 7},
		// The change in the fixed part for the three apply claim tables (claims, touches
		// and waits). A backup leaves them out and a restore leaves them empty,
		// and reads each only for its column check, 1 round trip, so each costs 1 less than the 2
		// that perOther gives.
		{"claimTable", -3},
		// The number of round trips of the statement that records a touch of every address for
		// the current state version of each workspace in the swap transaction. It is one
		// statement for the restore, not one for each workspace, so the count does not grow with
		// the units.
		{"claimTouchRestore", 1},
		// The check before the cleanup step deletes the temporary blob keys. No database
		// transaction covers the blob store.
		{"cleanupClaimCheck", restoreClaimCheckTrips},
		// The dev strip skips two counts of collection_defaults. The staged check reads it once.
		{"collectionDefaultsTable", -2 + 1},
		// The number of round trips of the read of the runner credentials that the swap drops:
		// one read of the handoff tokens and one of the job sessions whose runner the restored
		// data does not hold, under the lock of the control tables. A restore that drops a
		// credential also appends one audit entry; the restores of this test drop none.
		{"droppedRunnerCredential", 2},
		// The restore checks the columns of durable_expiries once and leaves it empty.
		// That takes one round trip where perOther gives two.
		{"durableExpiriesTable", -1},
		// The change in the fixed part for the write that marks ended backups failed. It was one
		// statement, and is now a transaction that checks the minimum binary version first:
		// begin, minimum version, write, commit. The count does not grow with the units.
		{"endedBackupMinimum", 3},
		// The swap keeps restore locks, reads live jobs, sets and resets the search path, reads
		// the database clock and open jobs, and records the lock inventory.
		// This fixture has no open job, so the cost is fixed at both sizes.
		{"endedJobs", 9},
		// The swap reads the clock, counts notifications, skips deliveries and moves the dispatcher cursors.
		{"endedNotifications", 4},
		// The change in the fixed part for the end of the sessions in the swap transaction: it
		// reads the clock of the database and ends the console sessions.
		// The backup of this test holds no session, so the swap writes no audit entry.
		// The count does not grow with the sessions or the units.
		{"endedSessions", 2},
		// The number of round trips that the two tables of the Git host event receipts take off
		// the fixed part: the receipts and their counter. A restore leaves each table empty and
		// reads it only for its column check, 1 round trip, so each costs 1 less than the 2 that
		// perOther gives.
		{"eventReceipt", -2},
		// The empty file_sets table costs two fewer trips than perTable.
		// The staged check and the two reads of blob references add three.
		{"fileSets", 3 - 2},
		// The change in the fixed part for the two tables of the first administrator. The
		// measured restore makes 3 round trips fewer than the model gives for them, at 3 and at
		// 30 units, so the count does not grow with the units:
		//
		//   - The marker table first_administrator is a table of Tables that the dev
		//     strip never counts: its rows hold the ID of a person that was never a dev
		//     person. It makes 5 round trips, 2 fewer than perTable gives, as for
		//     proxy_rule_sets. It has the 3 column checks, the count of the staged rows
		//     and the export read, and no count of the strip. The restore with
		//     server:restore-access brings the marker back from the backup, and a
		//     restore without it keeps the live marker: the kept rows are copied in the
		//     statements of the other access tables, so the step counts are the same.
		//   - The code table first_administrator_codes is emptied. It makes 1 round
		//     trip, its column check, which is 1 fewer than perOther gives: the swap
		//     deletes no row of it, and a backup holds none.
		{"firstAdministrator", -2 - 1},
		// The correction for the emptied follows_deliveries table. Restore only checks its
		// columns before the swap, even if the swap retries. That costs 1 round trip, so take 1
		// off the 2 that perOther gives.
		{"followsDeliveriesTable", -1},
		{"forgeStripClass", forgeStripClassTrips},
		// The change in the fixed part for the housekeeping principals and their grants. The
		// baseline seeds them, so the staged schema holds them before the load: the stage clears
		// the staged grants and the staged principals with one statement each. The admin of this
		// test is a static token, so before the seed the backup held no row of either table and
		// the load wrote no batch for them. The backup now holds the seeded rows (one principal
		// for each purpose, one grant on the installation for each purpose that acts on it and
		// one grant on acme for each purpose that acts inside a namespace), fewer rows than one
		// batch, so the load writes one batch transaction for each of the 2 tables. The count
		// does not grow with the units. TestHousekeepingSeedFitsOneBatch fails when the seeded
		// rows need more than one batch.
		{"housekeepingSeed", seedTables + seedTables*batchTransactionTrips},
	}
}

func restoreTerms2() []tripTerm {
	return []tripTerm{
		// The first start records the inherited IP allowlist lock, even when the switch is
		// unlocked. This gives settings_state its only row in this test. The restore loads that
		// row in one batch before the swap. A swap retry repeats no part of the load.
		{"inheritedLockBatch", batchTransactionTrips},
		// The issuer-key carry and drop, the redaction and tombstone carry in the swap, and
		// the staged checks of those records add 44 fixed round trips. The measured runs at 3
		// and at 30 stacks and workspaces both hold the same count, so it does not grow with the
		// units.
		{"issuerAndShredCarry", 44},
		// The change in the fixed part for job_artifact_sweep_cursor, the place of the walk of
		// the job artifact sweep. A backup holds none of its rows, and the restore only reads it
		// for its column check, 1 round trip, where perOther gives 2.
		{"jobSweepCursor", -1},
		{"keptFullSync", keptFullSyncTrips},
		{"keptRetraction", 2},
		// The change in the fixed part for the comparison of the runners and the join tokens with
		// the data before the swap: it locks the two tables, reads the clock of the database,
		// reads the runners, reads the join tokens, and reads whether the installation was empty.
		// The backup of this test holds no runner, so the swap writes nothing. The three reads do
		// not grow with the runners.
		{"keptRunner", 5},
		// The change in the fixed part for the record of the audit chain at the maintenance mode
		// of a restore: the enter and the leave each clear its note, and the leave first locks
		// the installation state and the record. The count does not grow with the units.
		{"leaveChain", 4},
		// Lock the live namespaces and read the highest failover version before the swap drops them.
		{"liveFailoverVersion", 2},
		// The change in the fixed part for the scan of the active work: each of the 2 scans of a
		// restore read the stacks of the installation with 3 statements before, and now reads the
		// running updates of the namespace with one statement. The count does not grow with the
		// units.
		{"maintenanceScanSaved", -6},
		// Enter and leave each store the stay, and leave reads it.
		{"maintenanceStay", 3},
		// The change in the fixed part for the three emptied tables of the second factors,
		// mfa_enrollment_codes, mfa_pending_sign_ins and mfa_recovery_codes. The restore only
		// reads each of them for its column check, 1 round trip, and perOther gives 2, so the
		// fixed part takes 1 off for each.
		{"mfaEmptiedTable", -3},
		{"mfaFactorStep", mfaFactorStepTrips},
		// This term removes the extra round trip that perOther counts for plan_upload_attempts. Restore
		// leaves the table empty and checks its columns once before the swap, even when the swap
		// retries.
		{"planUploadAttemptsTable", -1},
		// The change in the fixed part for the table runner_pool_proxy_settings, a table of
		// Tables that the dev strip never counts. The run makes 5 round trips for it, 2 fewer
		// than perTable gives, as for group_mappings.
		{"poolProxySettings", -2},
		// The restore makes two fewer trips for the empty ledger than for a table that the dev
		// strip counts. The difference is the same at both sizes.
		{"probeUsage", -2},
		// This test attaches no profile. The empty profile_attachments table adds
		// 9 round trips, 2 fewer than perTable gives at either size.
		{"profileAttachment", -2},
		// The change in the fixed part for profile_labels, the table of the labels of each
		// profile. No profile of this test has a label, so the table holds no row. It adds 9
		// round trips, 2 fewer than perTable gives, as for profile_tags. The count does not grow
		// with the units.
		{"profileLabel", -2},
		// The number of round trips that the table of the open sessions of profiles takes off the
		// fixed part. A restore leaves the table empty and reads it only for its column check, 1
		// round trip, so it costs 1 less than the 2 that perOther gives.
		{"profileOpenSession", -1},
		// The change in the fixed part for profile_references, the table of the reads of each
		// profile revision. No profile of this test reads another, so the table holds no row.
		// Measured against the restore before the table: it adds 9 round trips (2 column checks,
		// 1 check of the NOT NULL columns, 1 row count, 1 export read and the 4 statements of one
		// step check), 2 fewer than perTable gives. The count does not grow with the units.
		{"profileReference", -2},
		// The change in the fixed part for profile_retractions, the table of the retracted
		// revisions. No revision of this test is retracted, so the table holds no row. It adds 9
		// round trips, 2 fewer than perTable gives, as for profile_tags. The count does not grow
		// with the units.
		{"profileRetraction", -2},
		// The change in the fixed part for profile_tags, the table of the revision tags of each
		// profile. No profile of this test has a tag, so the table holds no row. Measured against
		// the restore before the table: it adds 9 round trips, 2 fewer than perTable gives, as
		// for profile_references. The count does not grow with the units.
		{"profileTag", -2},
		// The change in the fixed part for profile_revision_units, the table of the sources of
		// each profile revision. No profile of this test has a source, so the table holds no row,
		// and it costs the same 9 round trips as profile_references, 2 fewer than perTable gives.
		{"profileUnit", -2},
		// The change in the fixed part for the table proxy_rule_sets, a table of Tables that the
		// dev strip never counts. The run makes 5 round trips for it, 2 fewer than perTable
		// gives, as for group_mappings.
		{"proxyRuleSet", -2},
		// The change in the fixed part for the tables redactions and redaction_targets, which are
		// in Tables. The model gave 1744 round trips for the restore at 3 stacks and 3 workspaces
		// and 1879 at 30 stacks and 30 workspaces. The runs made 1740 and 1875, so the count is 4
		// fewer at both sizes and does not grow with the units. The runs save no redaction, so
		// the tables are empty. This is 2 fewer for each table, as for the tables that the dev
		// strip does not count. No run measured one table alone, so the term holds only the sum.
		// A backup matched the model.
		{"redactionTables", -4},
		// The restore only reads registry_sweep_cursor for its column check.
		{"registrySweepCursor", -1},
		// The change in the fixed part for the two tables of the remote runs,
		// configuration_versions and remote_runs. No workspace of this test has a remote run, so
		// the tables hold no row. Each adds 9 round trips, 2 fewer than perTable gives. The
		// restore adds 1 for the statement that ends the upload capabilities of the backup. The
		// count does not grow with the units.
		{"remoteRunTable", -2*2 + 1},
		// The change in the fixed part for the table member_removal_alerts. Like member_removals,
		// it costs 2 round trips fewer than a table in the model, because the dev strip counts no
		// rows in it. The restore reads the staged rows of the table once more, to refuse an
		// alert marker after the time of the restore, which adds 1 round trip.
		{"removalAlert", -2 + 1},
		// The change in the fixed part for the search path of the replay of the revocation
		// journal: it reads the search path of the transaction, sets it to the control schema for
		// the journal read, sets it to the live schema for the queries of the replay, and sets
		// the first value back. That is 4 statements. The count does not grow with the journal or
		// the units.
		{"replaySearchPath", 4},
		// The change in the fixed part for the rule of a sign-in path in the swap transaction: it
		// reads the installation settings of the restored data with one statement. The backup of
		// this test does not hold the password sign-in at "false", so the rule does not count the
		// providers. The count does not grow with the units.
		{"restoredSignInPath", 1},
		// The change in the fixed part for the tables self_service_requests and
		// self_service_revisions, which are in Tables. The dev strip counts no rows in them, so
		// each costs 2 round trips fewer than a table in the model, 4 fewer in all. The check of
		// the staged requests and the check of the staged revisions make one query each, 2 more
		// in all. The runs save no request, so the tables are empty. The swap reads the revisions
		// in flight, which it ends, with one query more. The count does not grow with the units.
		{"selfServiceRequestTables", -2*2 + 2 + 1},
		{"serverAuditLock", serverAuditLockTrips},
		// The change in the fixed part for session_keys, the table of the session key ring. A
		// backup holds none of its rows, and the restore only reads it for its column check, 1
		// round trip, where perOther gives 2.
		{"sessionKeyTable", -1},
		// The number of round trips of the audit entry that records the restore access setting
		// after a swap that takes the row from the backup. The restores of this test have no
		// reader of the live value, so the old value is unknown and the restore writes the entry,
		// which it did not write before. It was measured at 3 and at 30 units: the count does not
		// grow with the units or the tables.
		{"settingChangeEntry", 2},
	}
}

func restoreTerms3() []tripTerm {
	return []tripTerm{
		// The change in the fixed part for the tables output_sharing_rules and
		// output_sharing_rule_outputs, which are in Tables and which the dev strip never counts.
		// The run makes 5 round trips for each, 2 fewer than perTable gives, as for
		// proxy_rule_sets.
		{"sharingRule", -2 * 2},
		// The change in the fixed part for source_snapshots and source_snapshot_jobs, the tables
		// of the code of the jobs. A backup holds none of their rows, and the restore only reads
		// each for its column check, 1 round trip, where perOther gives 2.
		{"sourceSnapshotTable", -2},
		// The check before the stage step copies the backup. The copy runs in transactions of its
		// own that hold no fence.
		{"stageClaimCheck", restoreClaimCheckTrips},
		// The one query of the staged check of the agent HMAC key (checkStagedAgentKey). It does
		// not grow with the units.
		{"stagedAgentKeyCheck", 1},
		// The number of round trips of the staged check of the agent records
		// (checkStagedAgentRecords): a record without its principal, a sponsor without its
		// record, a record with a wrong number of sponsors, and a principal of the kind agent
		// without a record. It does not grow with the units or the tables.
		{"stagedAgentRecordCheck", 4},
		// The number of round trips of the staged check of the audit chain
		// (checkStagedAuditChain): one read of the newest change of the chain, one read of the
		// scopes, and for each scope the lowest sequence, the last start entry and one page of
		// the chain. The log of this test has the scopes @server and acme, and each scope holds
		// fewer entries than one page (audit.CheckPageSize). The count does not grow with the
		// units.
		{"stagedAuditChain", 2 + stagedAuditScopes*stagedAuditScopeTrips},
		// The number of round trips of the staged check of the grant IDs: checkStagedGrantIDs
		// reads the IDs of the staging schema in one query, once for each restore. The count is
		// fixed: it does not grow with the units or the tables.
		{"stagedGrantIDCheck", 1},
		// The stage reads all built-in and reserved principals in one query.
		{"stagedHousekeeping", 1},
		// The number of round trips of the staged check of the memberships of the housekeeping
		// principals: checkStagedHousekeepingMemberships reads the staging schema in one query,
		// once for each restore. The count is fixed: it does not grow with the units or the
		// tables.
		{"stagedHousekeepingMemberCheck", 1},
		// The staged check compares the namespaces of log versions and plans with their jobs,
		// checks for a missing job ID and looks up the first job with a log version. Each job
		// with a log version adds three more trips. This fixture has none.
		{"stagedJobArtifactCheck", 4},
		// The number of round trips of the staged check of the job rows: the check reads the job
		// rows of the staging schema in one statement, once for each restore. It does not grow
		// with the units or the tables.
		{"stagedJobCheck", 1},
		// The number of round trips of the staged checks of the principals of a namespace:
		// checkStagedNamespacePrincipalGrants and checkStagedNamespacePrincipalMemberships each
		// read the staging schema in one query, once for each restore. The count is fixed: it
		// does not grow with the units or the tables.
		{"stagedPrincipalCheck", 2},
		// The one query of the staged check of the probe ledger (checkStagedProbeUsage). It does
		// not grow with the units.
		{"stagedProbeUsageCheck", 1},
		// The number of round trips of the staged check of the tag values of the stacks:
		// checkStagedStackTags reads the stack_tags rows of the staging schema in one query, once
		// for each restore, and not once for each row. The count is fixed: it does not grow with
		// the units or the tables.
		{"stagedStackTagCheck", 1},
		// The number of round trips that the staged check of the trigger rows adds for the clock:
		// it reads the clock of the store in one statement, once for each restore. It does not
		// grow with the units or the tables.
		{"stagedTriggerClock", 1},
		{"stateBatchRead", stateBatchReadTrips},
		{"swapAccessSettingRead", swapAccessSettingReadTrips},
		{"swapFirstPass", swapFirstPassTrips},
		{"swapHousekeeping", swapHousekeepingTrips},
		{"swapLockSavepoint", -swapLockSavepointTrips},
		// Each swap attempt reads the stay under the installation lock.
		{"swapStayRead", 1},
		{"swapTryCount", swapTryCountTrips},
		// The number of round trips of the read of the restore access setting row in the swap
		// transaction: one SELECT after the swap and before the step record, so the record holds
		// the value that the installation uses. A swap that keeps the live row skips it, but the
		// restores of this test take the row from the backup. It does not grow with the units or
		// the tables.
		{"swappedSetting", 1},
		{"totpStripClass", totpStripClassTrips},
		// The number of round trips that the tables trust_bundles and trust_bundle_versions take
		// off the model. The measured restore makes 12 round trips for the two tables, 2 fewer
		// than the 14 that the model gives two tables. The run saves no bundle, so the tables are
		// empty.
		{"trustBundle", -2},
		// The swap marks the data unchecked, then the checks clear the mark. The
		// leave reads the mark. The end locks the installation and reads the mark.
		{"uncheckedRestore", 5},
		// The number of round trips by which the state version of each unit changes the fixed
		// part. The restore derives the versions with one statement for the workspaces and one
		// for the stacks: 2 round trips. A restore closes no write-back job, so it reads no
		// waiting jobs. The measured run also makes 3 round trips more than the model gives for
		// the table lists, where unit_state is a table that the restore empties and the two
		// earlier tables of state versions are gone. The measured runs at 3 and at 30 units both
		// hold these 5 round trips, so the count does not grow with the units.
		{"unitState", 5},
		// The finish step reads the restore row for the unproven key once.
		{"unprovenKeyRead", 1},
		// The number of round trips of the statement that expires the lease of every running
		// update in the swap transaction. It is one statement for the restore, not one for each
		// stack or update, so the count does not grow with the units.
		{"updateLeaseExpire", 1},
		// The restore keeps used_assertions to prevent a second use. As for
		// used_tickets, this costs one round trip more than perOther.
		{"usedAssertionTable", 1},
	}
}

// swapRetryTerms returns the parts of the cost of a failed attempt of the swap
// step, sorted by name, in the same form as restoreTerms.
func swapRetryTerms() []tripTerm {
	return []tripTerm{
		// The number of dev strip classes of the agent records (agent_record and agent_sponsor).
		// The attempt of the swap counts the rows of each class once.
		{"agentStripClass", 2},
		// The number of round trips of the check of the working break-glass accounts in a failed
		// attempt of the swap step: the read of the clock and the count before the swap. The
		// count after the swap does not run.
		{"breakGlassFloorRetry", 2},
		// The number of round trips of the list of the namespaces that hold a break-glass account
		// before the swap in a failed attempt of the swap step: ListBreakGlassNamespaceScopes.
		// The data of this test holds no break-glass account in a namespace, so the list adds no
		// count of a namespace. The list after the swap does not run.
		{"breakGlassScopeListRetry", 1},
		// The swap reads the clock, counts notifications, skips deliveries and moves the dispatcher cursors.
		{"endedNotifications", 4},
		// The dev strip counts external_principals once per attempt.
		{"externalStripClass", 1},
		{"forgeStripClass", forgeStripClassTrips},
		{"keptFullSync", keptFullSyncTrips},
		{"mfaFactorStep", mfaFactorStepTrips},
		// Each failed swap counts the preview exemptions of development
		// principals once before the rollback. It copies no rows.
		{"previewExemptionStripRetry", 1},
		{"serverAuditLock", serverAuditLockTrips},
		// The number of round trips of the reads of the restore access setting in the swap
		// decision of one attempt: readAccessSetting and the static reader
		// (pkg/backup/restore_access_setting.go:139 and :158) each make one read of a setting
		// through pkg/setting/service.go, which is one statement. The step runs the decision before the first statement
		// of
		// ApplyRestoreArea, the read of swapStartSQL, so the decision of the next attempt falls
		// in the round trips that withoutSwapRetries drops with the failed attempt. These reads
		// are new in the count: before the reach setting, the test server wired no settings
		// service, so both readers were nil and an attempt made no read of a setting. The reach
		// setting needs a settings service, so serverOptions and explicitStoreOptions now wire
		// one, and the readers of the restore access setting read through it in each attempt.
		// These reads are not reads of the reach setting: the request cache is a value of the
		// context, so each authorizer of one request shares the reach value.
		// The original dev strip counted sign_in_requests before the lock.
		// Sealed requests have no table to count on a failed swap.
		{"signInRequestStripRetry", -1},
		{"swapAccessSettingRead", swapAccessSettingReadTrips},
		{"swapFirstPass", swapFirstPassTrips},
		{"swapHousekeeping", swapHousekeepingTrips},
		{"swapLockSavepoint", -swapLockSavepointTrips},
		// Each swap attempt reads the stay under the installation lock.
		{"swapStayRead", 1},
		{"swapTryCount", swapTryCountTrips},
		{"totpStripClass", totpStripClassTrips},
	}
}

// swapAccessSettingReadTrips is the number of round trips of the two reads of the
// restore access setting in the swap decision. The term swapAccessSettingRead of
// swapRetryTerms has the reason.
const swapAccessSettingReadTrips = 2 * settingReadTrips

// TestTripTermsAreSorted checks that each term has its place: the names are in
// order, no name occurs two times and no term is 0.
func TestTripTermsAreSorted(t *testing.T) {
	t.Parallel()

	for name, terms := range map[string][]tripTerm{
		"restoreTerms":   restoreTerms(),
		"swapRetryTerms": swapRetryTerms(),
	} {
		for i, term := range terms {
			if term.trips == 0 {
				t.Errorf("%s: the term %q is 0, so remove it", name, term.name)
			}

			if i > 0 && terms[i-1].name >= term.name {
				t.Errorf("%s: the term %q must come before %q, and each name occurs one time",
					name, term.name, terms[i-1].name)
			}
		}
	}
}

// TestTripTotal checks that a negative term takes round trips off the count.
func TestTripTotal(t *testing.T) {
	t.Parallel()

	if got := tripTotal([]tripTerm{{"added", 5}, {"removed", -2}}); got != 3 {
		t.Errorf("tripTotal = %d, want 3", got)
	}
}
