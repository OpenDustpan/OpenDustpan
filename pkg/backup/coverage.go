package backup

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// ErrCoverage reports that the column list of a backup table and the live
// schema of the store differ (ADR 42, decision 5). A column that the list does
// not hold, or a listed column that the schema does not hold, fails the export.
// The error names the table and the column.
var ErrCoverage = errors.New("backup column list and schema differ")

// ControlTables lists the tables of the schema that a backup leaves out and
// a restore keeps: the live rows stay across the swap. The tables of
// durable operations hold claim tokens that only grow. A restore that
// brought back older tokens would give a new claim the token of a live
// holder, and the writes of that holder would pass the fence. A restore
// that brought back an older next run of a schedule would fire a tick
// again. The installation, backups and restores tables hold the state of
// this installation: a restore keeps the live rows, so the running restore
// stays readable during the swap and the pre-backup row survives it. The
// revocation journal holds the writes that only reduce access and that ran
// in maintenance mode: the swap keeps it and applies it to the restored
// access tables. The instance version rows describe the server processes
// that run now, so the swap keeps them. The store check rows describe the
// store of this installation at the time of a check, so the swap keeps
// them too. A blob delete lease names a deleter that runs now, so the swap
// keeps the live rows and the restore waits for them. The used CAS ticket
// records stay too: a restore must not let a
// ticket that a server used after the backup work again. The records of used
// SAML assertions stay for the same reason. The reservations
// of TOTP attempts stay too. A restore that replaces access deletes only
// the reservations of a person who has no factor in the restored data.
// The schema holds every table of Tables, ControlTables, EmptiedTables and
// DerivedTables, and no other table (schema_migrations and audit_chain_state aside, which
// the adapters keep as bookkeeping). Treat the list as a constant and never mutate it.
//
//nolint:gochecknoglobals // A shared frozen table list, as Tables is.
var ControlTables = []string{
	TableDurableOperations,
	TableDurableSteps,
	TableDurableSchedules,
	TableSignInFailures,
	TableTOTPAttempts,
	TableNameLocks,
	TableNameLockKey,
	TableUsedAssertions,
	TableUsedTickets,
	TableAuditChainCheck,
	TableAuditChainMark,
	TableBackups,
	TableRestores,
	TableInstallation,
	TableMaintenanceRevocations,
	TableInstanceVersions,
	TableAuditSigningKeys,
	TableBootstrapTokens,
	TableBootstrapTokenHashing,
	TableStoreChecks,
	TableBlobDeleteLeases,
	"runner_claims",
	"runner_handoff_tokens",
	"runner_sessions",
	"runner_nonces",
}

// EmptiedTables lists the tables of the schema that a backup leaves out and
// a restore leaves empty: the replay records of the Idempotency-Key header and
// the server key of their fingerprints, the heartbeats of the workers, the
// expired claims that the store can check again against those heartbeats, the
// reset codes and set-up codes of local users, the open passkey ceremonies,
// the pending sign-ins and the recovery codes of a second factor,
// the job tokens, the place of the walk of the job artifact sweep, the holds
// on the content blobs of the registry, the place of its sweep, the event
// receipts of the Git host and their counter, the open sessions of
// profiles, and the apply claims. A reset code that a restore
// brought back would set a password that an administrator gave out before
// the time of the restore. A ceremony lives 300 seconds, and a restore that
// brought one back would let an old challenge work again. A
// heartbeat describes the workers that run now, and the next beat of a worker
// makes its row again. The count of the expiries of an operation stays in its
// row, so an expired claim that a restore drops still counts. A replay record answers for the state
// at the time of the first request, so a replay after a restore of older state
// would answer for state that the restore removed. A restored job token would
// let a runner of an old job authenticate again. The place of the walk of the
// job artifact sweep is a hint: with no row, the next walk starts at the newest
// job. The code of the first
// administrator is a secret that lives 10 minutes: a restore never brings
// it back, and its marker table travels. A break-glass pass of a gate in
// error lives 15 minutes and is used once: a restore never brings one back. An open session holds a result that
// ends within hours: a restore that brought one back would let a caller read
// values after the end that the caller was told. A pending model connection
// document belongs to a probe that runs now: a restore that brought one back
// would let an old probe promote a document that the restore removed.
// The delivery table has no writer yet. It stays empty until publication ships.
// The restore also discards probe states and their start times. A
// pending sign-in lives for minutes, so a restore cancels it. A recovery code
// that a restore brought back would be valid again after its use. A backup
// holds no source snapshot, because it does not hold the blobs of one: the next
// job fetches its commit again. A backup
// holds no session key version, and a restore makes a new ring, so a copy of
// a backup opens no cookie and verifies no signed URL. The
// schema holds these tables and the tables of Tables, ControlTables and
// DerivedTables, and no other table.
// Treat the list as a constant and never mutate it.
//
//nolint:gochecknoglobals // A shared frozen table list, as Tables is.
var EmptiedTables = []string{
	"agent_connection_pending",
	"agent_probes",
	TableDurableExpiries,
	TableDurableHeartbeats,
	TableFirstAdministratorCodes,
	TableFollowsDeliveries,
	TableGateBreakGlassPasses,
	TableGitHostEventReceiptCount,
	TableGitHostEventReceipts,
	TableIdempotencyRecords,
	TableIdempotencyServerKey,
	TableJobArtifactSweepCursor,
	TableJobTokens,
	TableLocalUserResets,
	TableMFAEnrollmentCodes,
	TableMFAPendingSignIns,
	TableMFARecoveryCodes,
	TablePasskeyChallenges,
	"plan_upload_attempts", // A restore must not revive in-flight reservations.
	TableProfileOpenSessions,
	TableRegistryBlobHolds,
	TableRegistrySweepCursor,
	TableSessionKeys,
	TableSourceSnapshotJobs,
	TableSourceSnapshots,
	// A wait refers to a refused claim and its holder. Neither survives a restore.
	TableWorkspaceClaimWaits,
	TableWorkspaceClaims,
}

// DerivedTables returns the tables of the schema that a backup leaves out and
// that each kind of restore fills from the restored rows: the state version of
// each unit, and the touches of the apply claims. A state version names the
// state that an installation holds now, so a restore brings no stored value
// back. A restore records one touch of every address for each workspace with a
// state version, so a claim with a base from before the restore is refused.
//
// The schema holds the tables of Tables, ControlTables, EmptiedTables and
// DerivedTables, and no other table. The store suite restores a backup as each
// kind and fails when a table of this list has no row after it. Each call
// returns a new list.
func DerivedTables() []string {
	return []string{TableUnitState, TableWorkspaceClaimTouches}
}

// ErrSchemaRead reports that the store could not read its live schema to
// compare it with a column list. The driver error stays out of the value: an
// adapter translates it into this sentinel (CLAUDE.md, backend rules).
var ErrSchemaRead = errors.New("backup cannot read the live schema")

// Coverage is the port that compares the column list of each table in Tables
// with the live schema of the store. It returns ErrCoverage when they differ.
// The conformance suite runs it on both dialects.
type Coverage interface {
	CheckCoverage(ctx context.Context) error
}

// CheckColumns compares the column list of table with its live columns. The
// order of the names does not matter. It reports the first column that the
// list omits, and then the first listed column that the schema does not hold.
func CheckColumns(table string, listed, live []string) error {
	for _, column := range live {
		if !slices.Contains(listed, column) {
			return fmt.Errorf(
				"backup column list of table %q misses column %q: %w",
				table,
				column,
				ErrCoverage,
			)
		}
	}

	for _, column := range listed {
		if !slices.Contains(live, column) {
			return fmt.Errorf(
				"backup column list of table %q names unknown column %q: %w",
				table,
				column,
				ErrCoverage,
			)
		}
	}

	return nil
}
