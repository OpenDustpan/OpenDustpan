package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	_ backup.RestoreOperations    = (*Store)(nil)
	_ backup.RestoreStaging       = (*Store)(nil)
	_ backup.Applier              = (*Store)(nil)
	_ backup.AccessKeepingApplier = (*Store)(nil)
	_ backup.Fencer               = (*Store)(nil)
)

// GetRestore implements backup.RestoreOperations: it returns the restore row
// id, or ErrRestoreNotFound.
func (s *Store) GetRestore(ctx context.Context, id backup.RestoreID) (backup.RestoreRecord, error) {
	row, err := s.queries.GetRestore(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return backup.RestoreRecord{}, backup.ErrRestoreNotFound
	}

	if err != nil {
		return backup.RestoreRecord{}, fmt.Errorf("select restore: %w", err)
	}

	return restoreRecord(row)
}

// ListRestores implements backup.RestoreOperations: every restore row, newest
// first.
func (s *Store) ListRestores(ctx context.Context) ([]backup.RestoreRecord, error) {
	rows, err := s.queries.ListRestores(ctx)
	if err != nil {
		return nil, fmt.Errorf("select restores: %w", err)
	}

	out := make([]backup.RestoreRecord, 0, len(rows))

	for i := range rows {
		r, err := restoreRecord(db.GetRestoreRow(rows[i]))
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, nil
}

// restoreRecord converts a restore row into a domain record. A NULL end time
// reads as the zero time: the restore still runs. An unknown state reports a
// corrupt row: every writer validates the state first.
func restoreRecord(row db.GetRestoreRow) (backup.RestoreRecord, error) {
	var endedAt time.Time

	if row.EndedAtMs.Valid {
		endedAt = codec.FromMillis(row.EndedAtMs.Int64)
	}

	return codec.FromRestoreRow(codec.RestoreRow{
		ID:          row.ID,
		State:       row.State,
		BackupID:    row.BackupID,
		PreBackupID: row.PreBackupID,
		RequestedBy: row.RequestedBy,
		Error:       row.Error,
		StartedAtMs: row.StartedAtMs,
		EndedAtMs:   codec.OptionalMillis(endedAt),
		DevReport:   row.DevReport,
		CleanupWait: row.CleanupWait, DataUnchecked: row.DataUnchecked,
		// The column is an integer, so the value fits in int64.
		CleanupDeferrals: int64(row.CleanupDeferrals),
	})
}

// ApplyStaging implements backup.Applier: it swaps the staged restore schema
// into the live schema in one transaction (ADR 38 decision 6) and drops the
// staging area. The staged schema passed every check in StagePortable, so the
// swap cannot mix two installations. With no staged schema it reports
// ErrCorrupt and changes nothing.
func (s *Store) ApplyStaging(ctx context.Context) error {
	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if s.stagingSchema == "" {
		return backup.ErrCorrupt
	}

	staging := s.stagingSchema

	plan := swapPlan{
		restore:      "",
		staging:      staging,
		previous:     "",
		keepAccess:   false,
		keepSettings: nil,
		before:       nil,
		after:        nil,
	}
	if _, err := s.swapStaging(ctx, plan); err != nil {
		return err
	}

	s.stagingSchema = ""

	return nil
}

// swapPlan is one swap of a staging schema into the live schema.
type swapPlan struct {
	restore backup.RestoreID
	// staging is the staging schema that goes live.
	staging string
	// previous is the name of the old live schema after the swap. Empty
	// means the name of the live schema with the suffix _previous, and the
	// swap drops the old live schema in its transaction. A restore that runs
	// as a durable operation names it, and its cleanup drops it later.
	previous string
	// keepAccess keeps the current rows of the access tables.
	keepAccess bool
	// keepSettings lists the keys of the installation settings whose live rows
	// replace the staged rows, with or without keepAccess.
	keepSettings []string
	// before runs in the swap transaction after the swap lock and before
	// the first change: the first check of the step fence, with no lock on
	// the row of the operation, and the check of the installation state.
	before func(tx pgx.Tx) error
	// after runs at the end of the swap transaction, after the copy of the
	// durable control tables, with the result of the swap: the check of the
	// step fence and the record of the step.
	after func(tx pgx.Tx, kept backup.KeepAccessResult) error
}

// swapStaging renames the live schema aside, renames the staging schema to
// the live name, keeps the control tables of the live installation, and
// increments the failover version of every namespace, all in one
// transaction (ADR 38 decisions 6 and 7). With plan.keepAccess it keeps the
// current rows of the access tables. Without plan.previous it drops the old
// live schema in the same transaction. A failure rolls back and leaves the
// live schema in place. The staging schema carries its own
// schema_migrations, so the swapped schema keeps its version. Fencing in the
// same transaction means a crash after the swap cannot leave restored data
// with old failover versions: either both land or neither does. The SQLite
// adapter fences the staged file before its rename for the same guarantee: a
// file rename cannot share a transaction with SQL, so it carries
// already-fenced versions instead. It returns the count of the update
// leases that the swap expired.
func (s *Store) swapStaging(ctx context.Context, plan swapPlan) (backup.KeepAccessResult, error) {
	if !hasStagingPrefix(plan.staging) {
		return backup.KeepAccessResult{}, fmt.Errorf("apply staging schema %q: %w", plan.staging, backup.ErrCorrupt)
	}

	opts := pgx.TxOptions{
		IsoLevel:       pgx.ReadCommitted,
		AccessMode:     pgx.ReadWrite,
		DeferrableMode: pgx.NotDeferrable,
		BeginQuery:     "",
		CommitQuery:    "",
	}

	// Only a fenced restore has a durable holder. The two direct staging
	// methods have no holder and log no wait.
	wait := &swapWait{logger: nil, holder: nil, locked: false}
	if plan.before != nil {
		wait.logger = s.logger
	}

	defer wait.end()

	var kept backup.KeepAccessResult

	// Each attempt for the swap lock is a transaction of its own. An attempt
	// that does not get the lock rolls back before its first change, and
	// releases the lock of the scope @server.
	err := retrySwapLock(ctx, wait, func() error {
		return s.inLongTx(ctx, backupBound(), opts, func(tx pgx.Tx) error {
			return s.swapTx(ctx, tx, swapTry{plan: plan, wait: wait}, &kept)
		})
	})

	return kept, err
}

// swapTry is one attempt of the swap of plan. wait counts the wait for the
// swap lock over all the attempts.
type swapTry struct {
	plan swapPlan
	wait *swapWait
}

// swapTx is the transaction of swapStaging on tx. It sets kept as swapIn
// does.
//
// The swap takes the advisory lock of the scope @server first, before the swap
// lock on the revocation journal. A write that runs in maintenance mode takes
// the same advisory lock before it inserts into the journal, so the swap and
// those writes cannot deadlock. The lock lasts to the end of tx. When a
// snapshot read holds the swap lock, tx ends with errSwapLockHeld after one
// short wait, so the other writes of the scope do not wait for that read.
func (s *Store) swapTx(ctx context.Context, tx pgx.Tx, try swapTry, kept *backup.KeepAccessResult) error {
	run := func(_ context.Context, fn func(q *db.Queries) error) error {
		return fn(s.queries.WithTx(tx))
	}

	return runServerAuditTx(ctx, run, func(srv serverAuditTx) error {
		return s.swapLockedTx(ctx, tx, srv, try, kept)
	})
}

// swapLockedTx is swapTx after the transaction took the advisory lock of the
// server audit scope.
func (s *Store) swapLockedTx(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, try swapTry, kept *backup.KeepAccessResult,
) error {
	plan := try.plan

	var live string

	if err := statementOf("SELECT current_schema()").queryRow(ctx, tx).Scan(&live); err != nil {
		return fmt.Errorf("read live schema: %w", err)
	}

	if live == "" || live == plan.staging {
		return fmt.Errorf("apply staging schema %q over %q: %w", plan.staging, live, backup.ErrCorrupt)
	}

	// The swap lock comes before the swap touches a live table, so that no
	// snapshot read overlaps the swap.
	if err := lockSwap(ctx, tx, live, try.wait); err != nil {
		return err
	}

	if plan.before != nil {
		if err := plan.before(tx); err != nil {
			return err
		}
	} else if _, err := s.queries.WithTx(tx).LockInstallationState(ctx); err != nil {
		// The swap raises the highest failover version on this row. plan.before
		// of a durable restore locks the row at the same place.
		return fmt.Errorf("lock the installation row: %w", err)
	}

	// The checks cover the minimum binary version of the live schema, so
	// that a binary below it cannot swap in a schema that it built, and the
	// whole staging area, in the swap transaction, before the first rename,
	// also the access tables that a swap that keeps them does not take.
	if err := s.checkSwap(ctx, tx, plan.staging); err != nil {
		return err
	}

	if s.swapHook != nil {
		s.swapHook(ctx)
	}

	if err := s.swapInWithBreakGlassFloor(ctx, tx, srv, swapInTarget{plan: plan, live: live}, kept); err != nil {
		return err
	}

	return s.endSwapTx(ctx, tx, plan, *kept)
}

// endSwapTx runs the last step of plan and the hook before the commit in tx.
func (s *Store) endSwapTx(ctx context.Context, tx pgx.Tx, plan swapPlan, kept backup.KeepAccessResult) error {
	if plan.after != nil {
		if err := plan.after(tx, kept); err != nil {
			return err
		}
	}

	if s.swapBeforeCommitHook != nil {
		return s.swapBeforeCommitHook(ctx)
	}

	return nil
}

// swapInWithBreakGlassFloor swaps in.plan.staging in for in.live, and refuses a
// swap that lowers the working break-glass count below the floor, or that
// puts in a break-glass account with a local password. It counts the live
// data before the swap and the data that is live after it, in the same
// transaction.
func (s *Store) swapInWithBreakGlassFloor(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, in swapInTarget, kept *backup.KeepAccessResult,
) error {
	nowMs, nowErr := storeNow(ctx, s.queries.WithTx(tx))
	if nowErr != nil {
		return nowErr
	}

	at := codec.FromMillis(nowMs)

	q := s.queries.WithTx(tx)

	floor := principal.NewBreakGlassChange(nil, "", swapReader{q: q, at: at})

	if err := principal.Enforce(ctx, floor); err != nil {
		return err
	}

	if err := s.swapIn(ctx, tx, srv, in, kept); err != nil {
		return err
	}

	if err := checkBreakGlassPasswords(ctx, q); err != nil {
		return err
	}

	return principal.Enforce(ctx, floor)
}

// swapInTarget is the target of swapIn: the plan of the swap and the live
// schema of the installation.
type swapInTarget struct {
	plan swapPlan
	live string
}

// swapIn swaps in.plan.staging in for in.live in tx, after the swap lock and
// the checks, and sets kept to the count of the expired update leases. srv is
// the locked server audit transaction of tx.
func (s *Store) swapIn(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, in swapInTarget, kept *backup.KeepAccessResult,
) error {
	// Defense in depth: the service and the restore route decide which keys a
	// caller may take from a backup; this layer keeps the live row of each
	// named key itself and refuses a key that is not on the list.
	if err := keepLiveSettings(ctx, tx, in.live, in.plan.staging, in.plan.keepSettings); err != nil {
		return err
	}

	if s.swapAfterKeepHook != nil {
		if hookErr := s.swapAfterKeepHook(ctx); hookErr != nil {
			return hookErr
		}
	}

	if in.plan.keepAccess {
		if err := s.keepLiveAccess(ctx, tx, in); err != nil {
			return err
		}
	}

	previous, drop := previousSchema(in.live, in.plan.previous)

	return s.swapSchemas(ctx, tx, srv, swapNames{
		restore: in.plan.restore, keepAccess: in.plan.keepAccess,
		live: in.live, previous: previous, staging: in.plan.staging, drop: drop,
	}, kept)
}

// swapSchemas moves the live schema aside, moves the staged schema live and
// ends the swap, in tx. It is the only place of the two renames and the only
// caller of finishSwap, so no kind of restore puts data live without each step
// of finishSwap.
func (s *Store) swapSchemas(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames, kept *backup.KeepAccessResult,
) error {
	stmt := statementOf("ALTER SCHEMA " + pgIdent(names.live) + " RENAME TO " + pgIdent(names.previous))
	if _, err := stmt.exec(ctx, tx); err != nil {
		return fmt.Errorf("move live schema aside: %w", err)
	}

	stmt = statementOf("ALTER SCHEMA " + pgIdent(names.staging) + " RENAME TO " + pgIdent(names.live))
	if _, err := stmt.exec(ctx, tx); err != nil {
		return fmt.Errorf("move staged schema live: %w", err)
	}

	return s.finishSwap(ctx, tx, srv, names, kept)
}

// previousSchema returns the name of the old live schema after a swap, and
// whether the swap drops it: the name that the plan gives, kept for the
// cleanup, or the live name with the suffix _previous, dropped at once.
func previousSchema(live, planned string) (string, bool) {
	if planned != "" {
		return planned, false
	}

	return live + "_previous", true
}

// swapNames are the schemas of one swap: the live name, the name of the old
// live schema, the staging schema, and whether the swap drops the old live
// schema. keepAccess is true for a swap that kept the live access tables.
type swapNames struct {
	restore    backup.RestoreID
	keepAccess bool
	live       string
	previous   string
	staging    string
	drop       bool
}

// finishSwap ends the swap of each kind of restore in tx, with srv the locked
// server audit transaction of tx: it keeps the audit chain state of this
// installation, keeps the durable control tables of the live installation,
// takes away the access that ended before the swap (see settleRestoredAccess),
// reads the live jobs, fences the restored namespaces and keeps the holds and
// locks of earlier restores. It drops the staging control schema and, when
// names.drop is true, the old live schema. It derives the restored rows and ends
// the open jobs of the backup. The result includes the expired leases, held
// units, runners, notifications, retractions and jobs.
// The installation, backup, restore and revocation journal tables live in the
// control schema, which the swap never renames. They stay across the swap.
//
// The check of the step fence under the lock of the row of the operation
// comes after all of this, at the end of the swap transaction. So a renewal
// of the claim of the restore does not wait for the checks of the staging
// area and the renames. It still waits from the lock of the durable control
// tables in keepControlTables to the commit: through the copy of those
// tables, the replay of the revocations and the fence of the namespaces.
// That time grows with the size of the installation.
func (s *Store) finishSwap(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames, kept *backup.KeepAccessResult,
) error {
	live, previous := names.live, names.previous

	if err := keepChainState(ctx, tx, live, previous); err != nil {
		return err
	}

	waiting, waitErr := endWaitingNotifications(ctx, tx, srv, live)
	if waitErr != nil {
		return waitErr
	}

	kept.Notifications = waiting

	settled, accessErr := s.settleRestoredAccess(ctx, tx, srv, names)
	if accessErr != nil {
		return accessErr
	}

	kept.Runners, kept.Shreds, kept.IssuerKeys, kept.Retractions = settled.Runners, settled.Shreds,
		settled.IssuerKeys, settled.Retractions

	version, versionErr := nextFailoverVersion(ctx, tx, live, previous)
	if versionErr != nil {
		return versionErr
	}

	before, readErr := readLiveJobs(ctx, tx, live, previous)
	if readErr != nil {
		return readErr
	}

	if err := fenceRestored(ctx, tx, live, version, kept); err != nil {
		return err
	}

	if err := keepRestoreHoldsAndLocks(ctx, tx, srv.open, names, kept); err != nil {
		return err
	}

	if err := dropSwapSchemas(ctx, tx, names); err != nil {
		return err
	}

	if err := s.deriveRestored(ctx, tx, live); err != nil {
		return err
	}

	if err := endRestoredSelfService(ctx, srv.open, names.restore); err != nil {
		return err
	}

	ended, err := endRestoredJobs(ctx, names.restore, restoredJobsInputs{
		tx: tx, open: srv.open, live: live, before: before,
	})
	if err != nil {
		return err
	}

	kept.Jobs = ended

	return nil
}

// keepRestoreHoldsAndLocks reads the holds and locks from the previous
// schema before the swap drops it. It runs after the new namespace fence is
// set, so the opening audit entries carry that fence. It records the units
// still held in kept.
func keepRestoreHoldsAndLocks(
	ctx context.Context, tx pgx.Tx, open auditlock.Open, names swapNames, kept *backup.KeepAccessResult,
) error {
	held, err := mergeChangeHolds(ctx, tx, open, names.live, names.previous)
	if err != nil {
		return err
	}

	kept.HeldUnits = held

	return keepRestoreLocks(ctx, tx, names.live, names.previous)
}

// dropSwapSchemas drops the old data when the restore has no cleanup step
// and always drops the temporary control schema. The caller has already
// read the old namespaces to set the failover version.
func dropSwapSchemas(ctx context.Context, tx pgx.Tx, names swapNames) error {
	// The drop stays in the swap transaction. It waits for each statement in
	// flight that still reads an old table, so no statement reads the old
	// tables after the swap commits. A restore that runs as a durable
	// operation keeps the old schema for its cleanup step instead.
	if names.drop {
		if _, err := statementOf("DROP SCHEMA "+pgIdent(names.previous)+" CASCADE").exec(ctx, tx); err != nil {
			return fmt.Errorf("drop previous schema: %w", err)
		}
	}

	stmt := statementOf(
		"DROP SCHEMA IF EXISTS " + pgIdent(names.staging+"_control") + " CASCADE",
	)

	if _, err := stmt.exec(ctx, tx); err != nil {
		return fmt.Errorf("drop staging control schema: %w", err)
	}

	return nil
}

// deriveRestored writes, in tx, the rows of the restored schema live that come
// from its other rows: the unit states, and the touches of the claims.
func (s *Store) deriveRestored(ctx context.Context, tx pgx.Tx, live string) error {
	if err := deriveUnitState(ctx, tx, live, s.logger); err != nil {
		return err
	}

	return deriveClaimTouches(ctx, tx, live)
}

// keepControlTablesWithFactors runs the step of the second factors, copies the
// control tables and appends the entries of the step, in tx. A swap that keeps
// the access tables already holds the live factors and recovery codes, so it
// has no step of the second factors.
func (s *Store) keepControlTablesWithFactors(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames,
) error {
	if names.keepAccess {
		return s.keepControlTables(ctx, tx, srv, names.live, names.previous)
	}

	// The second-factor step reads the live rows before the copy of the
	// control tables replaces the attempts of the restored schema.
	mfa, err := secondFactorStep(ctx, tx, srv, names.live, names.previous)
	if err != nil {
		return err
	}

	if err := s.keepControlTables(ctx, tx, srv, names.live, names.previous); err != nil {
		return err
	}

	return appendMFARestore(ctx, srv, mfa)
}

// settleRestoredAccess takes away the access that the restored rows must not
// give after the swap, in tx, for each kind of restore. It keeps the control
// tables before it replays revocations. The rows of the installation before the swap are in the schema names.previous.
// The restored rows are in names.live. A step that carries a reduction of access
// from the one to the other belongs here: the drop of names.previous comes
// later. It returns what it did with the runners, the join tokens, the removed
// content, the signing keys and the retracted profile revisions.
func (s *Store) settleRestoredAccess(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames,
) (backup.KeepAccessResult, error) {
	if err := s.keepControlTablesWithFactors(ctx, tx, srv, names); err != nil {
		return backup.KeepAccessResult{}, err
	}

	// Apply again the revocations that ran in this stay in maintenance mode, so
	// the swap does not bring back what an operator ended. A swap that keeps the
	// access tables needs it too: the runners and their join tokens come from
	// the backup.
	if err := s.replayRevocations(ctx, srv, tx, names.live, names.restore); err != nil {
		return backup.KeepAccessResult{}, err
	}

	runners, err := carryRunnerChanges(ctx, tx, srv, names)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	// Remove again what a person removed after the backup.
	shreds, err := applyShreds(ctx, tx, srv, names)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	retractions, err := carryRetractions(ctx, tx, srv, names)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	issuer, err := carryIssuerKeys(ctx, tx, srv, names)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	kept := backup.KeepAccessResult{
		HeldUnits:           nil,
		ExpiredUpdateLeases: 0,
		Runners:             runners,
		Shreds:              shreds,
		IssuerKeys:          issuer,
		Retractions:         retractions,
		Jobs:                backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0},
		Notifications:       backup.EndedNotifications{WaitingDeliveries: 0, UnroutedNotifications: 0},
	}

	return kept, endRestoredSessions(ctx, srv, tx, names.live, names.restore)
}

// deriveClaimTouches records, in tx, one touch of every address for each
// workspace of the restored schema live that has a state version. A restore
// empties the touches and brings none back, so without this touch a claim with
// a base before the restore would pass the touched-base check. The touch names
// the current version, or the version that was finalized last when no version
// is current, and the latest finalize time of the workspace, at least 1. So a
// claim on any other version of the restored schema is stale, a claim on the
// current version is not, and a version that commits after the restore gets a
// later finalize time. The write is one statement. The touches table is empty
// after the swap, so each touch is the first of its workspace.
func deriveClaimTouches(ctx context.Context, tx pgx.Tx, live string) error {
	schema := pgIdent(live)
	versions := schema + ".state_versions"
	insert := "INSERT INTO " + schema + ".workspace_claim_touches" +
		" (workspace_id, seq, version_id, addresses, finalized_at_ms, all_addresses)" +
		" SELECT w.id, 1," +
		" CASE WHEN w.current_state_version_id <> '' THEN w.current_state_version_id ELSE" +
		" (SELECT l.id FROM " + versions + " AS l WHERE l.workspace_id = w.id" +
		" ORDER BY l.finalized_at_ms DESC, l.id ASC LIMIT 1) END," +
		" '[]'," +
		" GREATEST(1, (SELECT COALESCE(MAX(l.finalized_at_ms), 0) FROM " + versions + " AS l" +
		" WHERE l.workspace_id = w.id))," +
		" true" +
		" FROM " + schema + ".workspaces AS w" +
		" WHERE EXISTS (SELECT 1 FROM " + versions + " AS l WHERE l.workspace_id = w.id)"

	if _, err := statementOf(insert).exec(ctx, tx); err != nil {
		return fmt.Errorf("record the claim touches of the restore: %w", err)
	}

	return nil
}

// deriveUnitState records the state version of every unit of the restored
// schema live in unit_state, in tx: a restore derives the version from the
// restored rows and brings no stored version back. A workspace takes the state
// version that its row makes current, a stack the digest of its last
// checkpoint.
//
// A restored version is not final: it predates the delivery of any waiting
// job, so the final fields stay empty and a write-back job that waits for a
// state version keeps waiting. The write is one statement for the workspaces
// and one for the stacks, through the one writer of unit_state.
func deriveUnitState(ctx context.Context, tx pgx.Tx, live string, logger *slog.Logger) error {
	return publishUnitState(ctx, db.New(tx), unitStateWrite{
		locked: auditlock.Tx{}, kind: unitStateWriteRestore, nsName: "", unitID: "", version: "", final: false,
		origin: identity.StateOrigin{Job: "", Commit: ""}, atMs: 0, exec: tx, schema: live, logger: logger,
	})
}

// nextFailoverVersion returns the failover version that a swap gives to every
// restored namespace. It is above each version that this installation used and
// above each version in the backup, so a write that read a version before the
// restore stays fenced. The highest version that is used is in two places: the
// namespaces of the schema previous, the data that was live before the swap,
// and the installation row, which also covers the namespaces that an earlier
// restore removed. The installation row is in the control schema of live, which
// a swap never renames. A swap calls it before it drops previous.
//
// It locks the table against each write until tx ends, because a write that
// raises a version after the read would let that version come back in the
// restored data. The lock waits for the writes in progress. The fence check of
// a write only shares the row of its namespace, so it does not wait.
func nextFailoverVersion(ctx context.Context, tx pgx.Tx, live, previous string) (int64, error) {
	table := pgIdent(previous) + ".namespaces"

	if _, err := statementOf("LOCK TABLE "+table+" IN SHARE MODE").exec(ctx, tx); err != nil {
		return 0, fmt.Errorf("lock the namespaces of the live schema: %w", err)
	}

	query := "SELECT GREATEST((SELECT COALESCE(MAX(failover_version), 0) FROM " + table + "), " +
		"(SELECT COALESCE(MAX(failover_version), 0) FROM " + pgIdent(live) + ".namespaces), " +
		"(SELECT failover_version_floor FROM " + pgIdent(live+controlSuffix) + ".installation WHERE id = 1))"

	var used int64

	if err := statementOf(query).queryRow(ctx, tx).Scan(&used); err != nil {
		return 0, fmt.Errorf("read the highest failover version: %w", err)
	}

	version, err := codec.NextFailoverVersion(used)
	if err != nil {
		return 0, fmt.Errorf("fence namespaces after restore: %w", err)
	}

	return version, nil
}

// errNoInstallationRow reports a control schema without its installation row.
var errNoInstallationRow = errors.New("the installation row is missing")

// fenceRestored gives every namespace of the restored schema live the new
// failover version (see nextFailoverVersion), and stores it as the highest one
// that the installation used. So a later restore gives a version above it, and
// a later namespace does not start below it. One statement writes both, so
// neither can miss.
//
// It also releases the workspace locks, ends upload capabilities, expires the lease of
// every running update and resets the audit sink cursors and leases, in tx. It
// sets kept.ExpiredUpdateLeases to the count of the expired leases. The
// control tables stay across the swap, so the running restore row of this
// installation stays readable during the swap and no restored running row
// needs failing.
func fenceRestored(ctx context.Context, tx pgx.Tx, live string, version int64, kept *backup.KeepAccessResult) error {
	fenceNamespaces := "WITH fenced AS (UPDATE " + pgIdent(live) + ".namespaces SET failover_version = $1) " +
		"UPDATE " + pgIdent(live+controlSuffix) + ".installation SET failover_version_floor = $1 WHERE id = 1"

	stored, fenceErr := statementOf(fenceNamespaces).exec(ctx, tx, version)
	if fenceErr != nil {
		return fmt.Errorf("fence namespaces after restore: %w", fenceErr)
	}

	if stored.RowsAffected() != 1 {
		return fmt.Errorf("fence namespaces after restore: %w", errNoInstallationRow)
	}

	// The client picks the lock ID of a workspace, so the ID alone cannot tell
	// a lock from before the restore from a lock after it. The restore
	// releases every workspace lock, and a client from before the restore
	// takes a new lock. A lock that an earlier restore set stays: no client
	// holds it, and only a person who examined the workspace ends it.
	releaseLocks := "UPDATE " + pgIdent(live) + ".workspaces " +
		"SET lock_id = '', lock_holder = '', lock_reason = '', lock_token_id = '', lock_job_id = '', locked_at_ms = 0 " +
		"WHERE (lock_id <> '' OR lock_holder <> '') AND lock_holder <> $1"

	if _, err := statementOf(releaseLocks).exec(ctx, tx, workspace.RestoreLockHolder); err != nil {
		return fmt.Errorf("release workspace locks after restore: %w", err)
	}

	clearInventory := "UPDATE " + pgIdent(live) + ".inventory " +
		"SET lock_holder = NULL, lock_since_ms = NULL, lock_operation = NULL WHERE tool = $1"

	if _, err := statementOf(clearInventory).exec(ctx, tx, inventoryToolOpenTofu); err != nil {
		return fmt.Errorf("clear workspace inventory locks after restore: %w", err)
	}

	// A configuration version that waits in the backup can have taken a content
	// after the backup. With its old end, the capability would take a second
	// content.
	endUploads := "UPDATE " + pgIdent(live) + ".configuration_versions " +
		"SET upload_expires_at_ms = 0 WHERE upload_expires_at_ms <> 0"

	if _, err := statementOf(endUploads).exec(ctx, tx); err != nil {
		return fmt.Errorf("end configuration uploads after restore: %w", err)
	}

	// The backup holds the lease columns of an update that ran when the backup
	// was made. The restore expires the lease of every running update, so the
	// CLI that holds the lease token from before the restore cannot save a
	// checkpoint, renew its lease or complete the update. The update stays
	// running and keeps the stack locked: an operator ends it with a cancel,
	// which builds the journal as for any update. The revision moves with the
	// change of the row.
	expireLeases := "UPDATE " + pgIdent(live) + ".updates " +
		"SET lease_expires_at_ms = 0, revision = revision + 1 WHERE status = $1"

	tag, err := statementOf(expireLeases).exec(ctx, tx, string(stack.StatusRunning))
	if err != nil {
		return fmt.Errorf("expire update leases after restore: %w", err)
	}

	kept.ExpiredUpdateLeases = tag.RowsAffected()

	// The restored log can reuse sequences that a sink already holds, and
	// a restored cursor can point past the restored entries. A reset makes
	// every sink receive the restored log again from its first entry. A
	// restored lease could block that reship, so the reset releases every
	// lease too.
	if _, err := statementOf("DELETE FROM "+pgIdent(live)+".audit_sink_cursors").exec(ctx, tx); err != nil {
		return fmt.Errorf("reset audit sink cursors after restore: %w", err)
	}

	if _, err := statementOf("DELETE FROM "+pgIdent(live)+".audit_sink_leases").exec(ctx, tx); err != nil {
		return fmt.Errorf("reset audit sink leases after restore: %w", err)
	}

	return nil
}

// keepControlTables replaces the rows of the durable control tables in the
// restored schema live with the rows of the schema previous, in tx, and
// records the runner credentials that the copy does not keep, in the audit
// scope @server through srv, the locked server audit transaction of tx. A restore
// keeps the control tables of the live installation: the claim tokens of
// durable operations only grow, and an older token from a backup would let a
// stale holder write. The installation, backups and restores control tables
// live in the control schema, which the swap never renames, so they stay
// with no copy. The lock holds every durable operation write of another
// instance out until the swap commits, so the copy has the last committed
// rows.
//
// The durable operations and steps grow with the age of the installation,
// so their copy runs in two passes. The first pass copies all their rows
// before the lock, while the renewal of the claim of the restore can still
// write. The second pass, under the lock, changes only the rows that differ.
// So the time that a renewal waits for the lock does not grow with the
// count of durable operations and steps.
func (s *Store) keepControlTables(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, live, previous string,
) error {
	kept, err := keptControlTables()
	if err != nil {
		return err
	}

	if bulkErr := execControlCopy(ctx, tx, durableBulkCopy(live, previous, kept)); bulkErr != nil {
		return bulkErr
	}

	if s.swapBeforeLockHook != nil {
		s.swapBeforeLockHook(ctx)
	}

	locks := make([]string, 0, len(kept))
	for _, spec := range kept {
		locks = append(locks, pgIdent(previous)+"."+spec.table)
	}

	// The lock holds every durable operation write of another instance out
	// until the swap commits, so the copy has the last committed rows.
	lock := "LOCK TABLE " + strings.Join(locks, ", ") + " IN EXCLUSIVE MODE"

	if _, lockErr := statementOf(lock).exec(ctx, tx); lockErr != nil {
		return fmt.Errorf("keep control tables: %w", lockErr)
	}

	// The copy drops the live handoff tokens and job sessions whose runner
	// the restored schema does not hold. Read them under the lock, before
	// the copy: the copy removes them, and this read is the only record of
	// them.
	dropped, err := droppedRunnerCredentials(ctx, tx, live, previous)
	if err != nil {
		return err
	}

	if copyErr := execControlCopy(ctx, tx, lockedControlCopy(live, previous, kept)); copyErr != nil {
		return copyErr
	}

	return appendDroppedRunnerCredentials(ctx, srv, dropped)
}

// execControlCopy runs each statement of stmts in tx, in order.
func execControlCopy(ctx context.Context, tx pgx.Tx, stmts []string) error {
	for _, stmt := range stmts {
		if _, execErr := statementOf(stmt).exec(ctx, tx); execErr != nil {
			return fmt.Errorf("keep control tables: %w", execErr)
		}
	}

	return nil
}

// statementsPerTable is the count of statements of the copy of one table: a
// delete and a copy.
const statementsPerTable = 2

// durableDeltaTables is the count of the control tables that the swap
// copies in two passes.
const durableDeltaTables = 2

// durableDeltaKey returns the key columns of the control table, and true,
// when the swap copies it in two passes: the durable operations and their
// steps.
func durableDeltaKey(table string) ([]string, bool) {
	switch table {
	case backup.TableDurableOperations:
		return []string{"id"}, true
	case backup.TableDurableSteps:
		return []string{pgColOperationID, pgColName}, true
	default:
		return nil, false
	}
}

// durableBulkCopy returns the statements of the first pass of the copy of
// the durable operations and steps of kept: delete the rows of the restored
// schema live and copy every row of the schema previous, steps after their
// operations. The pass takes no lock, so its rows can be older than the last
// committed rows. The second pass of lockedControlCopy makes them equal.
func durableBulkCopy(live, previous string, kept []pgCopyTable) []string {
	stmts := make([]string, 0, durableDeltaTables*statementsPerTable)

	for _, spec := range slices.Backward(kept) {
		if _, ok := durableDeltaKey(spec.table); ok {
			stmts = append(stmts, "DELETE FROM "+pgIdent(live)+"."+spec.table)
		}
	}

	for _, spec := range kept {
		if _, ok := durableDeltaKey(spec.table); ok {
			columns := strings.Join(spec.columns, ", ")

			stmts = append(stmts, "INSERT INTO "+pgIdent(live)+"."+spec.table+" ("+columns+") SELECT "+
				columns+" FROM "+pgIdent(previous)+"."+spec.table+" p"+bulkStepFilter(live, spec.table))
		}
	}

	return stmts
}

// bulkStepFilter returns the condition of the first pass of the copy of the
// table: for the durable steps, only the steps whose operation the restored
// schema live holds. Each statement of the first pass reads the rows that
// committed at its start, so an operation and its step that commit after the
// copy of the operations and before the copy of the steps would break the
// foreign key of the step and roll back the swap. The second pass copies
// such a step under the lock. Other tables get no condition.
func bulkStepFilter(live, table string) string {
	if table != backup.TableDurableSteps {
		return ""
	}

	return " WHERE EXISTS (SELECT 1 FROM " + pgIdent(live) + "." + backup.TableDurableOperations +
		" o WHERE o.id = p." + pgColOperationID + ")"
}

// lockedControlCopy returns the statements of the copy under the lock. Each
// control table that durableDeltaKey does not name gets all its rows again:
// those tables stay small. The durable operations and steps get the second
// pass: delete each row of the restored schema live that no row of the schema
// previous equals in all columns, and insert each row of previous whose key
// live does not hold. A delete of an operation deletes its steps too. After
// the pass, the rows of each table are equal in the two schemas, whatever
// rows the first pass left. The deletes run children first, the copies
// parents first: backup.ControlTables lists the parents first.
func lockedControlCopy(live, previous string, kept []pgCopyTable) []string {
	stmts := make([]string, 0, statementsPerTable*len(kept))

	for _, spec := range slices.Backward(kept) {
		target := pgIdent(live) + "." + spec.table

		key, delta := durableDeltaKey(spec.table)
		if !delta {
			stmts = append(stmts, "DELETE FROM "+target)

			continue
		}

		stmts = append(stmts, "DELETE FROM "+target+" t WHERE NOT EXISTS (SELECT 1 FROM "+
			pgIdent(previous)+"."+spec.table+" p WHERE "+keyMatch(key, "p", "t")+" AND "+
			rowOf(spec.columns, "p")+" IS NOT DISTINCT FROM "+rowOf(spec.columns, "t")+")")
	}

	for _, spec := range kept {
		columns := strings.Join(spec.columns, ", ")
		target := pgIdent(live) + "." + spec.table

		key, delta := durableDeltaKey(spec.table)
		if !delta {
			stmts = append(stmts, "INSERT INTO "+target+" ("+columns+") SELECT "+
				keepSelect(live, spec)+" FROM "+keepFrom(live, previous, spec))

			continue
		}

		stmts = append(stmts, "INSERT INTO "+target+" ("+columns+") SELECT "+rowList(spec.columns, "p")+
			" FROM "+pgIdent(previous)+"."+spec.table+" p WHERE NOT EXISTS (SELECT 1 FROM "+target+
			" t WHERE "+keyMatch(key, "p", "t")+")")
	}

	return stmts
}

// keyMatch returns the SQL condition that the key columns of the rows a and b
// are equal. The names are fixed names of this file.
func keyMatch(key []string, a, b string) string {
	parts := make([]string, 0, len(key))
	for _, column := range key {
		parts = append(parts, a+"."+column+" = "+b+"."+column)
	}

	return strings.Join(parts, " AND ")
}

// rowOf returns the row value of columns of the row alias.
func rowOf(columns []string, alias string) string {
	return "ROW(" + rowList(columns, alias) + ")"
}

// rowList returns columns, each qualified with alias, as a select list.
func rowList(columns []string, alias string) string {
	parts := make([]string, 0, len(columns))
	for _, column := range columns {
		parts = append(parts, alias+"."+column)
	}

	return strings.Join(parts, ", ")
}

// droppedRunnerCredentials returns the live handoff tokens and job sessions
// whose runner the restored schema live does not hold. It reads them in tx,
// after the lock of the control tables and before the copy replaces their
// rows. The runner IDs come back sorted and with no repetition.
func droppedRunnerCredentials(
	ctx context.Context, tx pgx.Tx, live, previous string,
) (backup.DroppedRunnerCredentials, error) {
	dropped := " WHERE NOT EXISTS (SELECT 1 FROM " + pgIdent(live) + ".runners r WHERE r.id = t.runner_id)"

	tokens := "SELECT t.runner_id FROM " + pgIdent(previous) + ".runner_handoff_tokens t" + dropped
	sessions := "SELECT t.runner_id FROM " + pgIdent(previous) + ".runner_sessions t" + dropped

	tokenRunners, err := runnerIDsOf(ctx, tx, tokens)
	if err != nil {
		return backup.DroppedRunnerCredentials{}, err
	}

	sessionRunners, err := runnerIDsOf(ctx, tx, sessions)
	if err != nil {
		return backup.DroppedRunnerCredentials{}, err
	}

	return backup.NewDroppedRunnerCredentials(
		int64(len(tokenRunners)), int64(len(sessionRunners)), append(tokenRunners, sessionRunners...),
	), nil
}

// runnerIDsOf runs query in tx and returns the runner_id of every row.
func runnerIDsOf(ctx context.Context, tx pgx.Tx, query string) ([]string, error) {
	rows, err := statementOf(query).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read dropped runner credentials: %w", err)
	}

	defer rows.Close()

	var out []string

	for rows.Next() {
		var id string

		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read dropped runner credentials: %w", err)
		}

		out = append(out, id)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read dropped runner credentials: %w", err)
	}

	return out, nil
}

// endRestoredSessions ends each console session in the restore transaction
// and records one audit entry if it changed a row. It runs after replay of
// the revocations, so the time and reason of an earlier end survive.
// The restore drops the session key ring that opened sign-in cookies.
//
// Defense in depth: the replay ends the sessions that were revoked in this
// stay in maintenance mode, and the empty session key ring ends the access
// cookies. This end stays and does not rely on them.
func endRestoredSessions(
	ctx context.Context, srv serverAuditTx, tx pgx.Tx, live string, restore backup.RestoreID,
) error {
	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return err
	}

	end := "UPDATE " + pgIdent(live) + ".sessions SET ended_at_ms = $1, end_reason = $2 WHERE ended_at_ms IS NULL"

	sessions, err := statementOf(end).exec(ctx, tx, nowMs, string(session.ReasonRestore))
	if err != nil {
		return fmt.Errorf("end restored sessions: %w", err)
	}

	if sessions.RowsAffected() == 0 {
		return nil
	}

	entry := backup.EndedSessionsEntry(
		restore, sessions.RowsAffected(), 0, codec.FromMillis(nowMs),
	)
	if _, err := appendServerEntry(ctx, srv, entry); err != nil {
		return fmt.Errorf("append ended sessions entry: %w", err)
	}

	return nil
}

// appendDroppedRunnerCredentials appends the audit entry of the dropped
// runner credentials in srv, the locked server audit transaction of the
// swap, after the copy replaced the rows of the restored schema. The entry is
// of the scope @server, so it goes through appendServerEntry. It writes no
// entry when the copy dropped nothing. The entry follows the chain state that
// the swap kept.
func appendDroppedRunnerCredentials(
	ctx context.Context,
	srv serverAuditTx,
	dropped backup.DroppedRunnerCredentials,
) error {
	if dropped.Empty() {
		return nil
	}

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return err
	}

	if _, err := appendServerEntry(ctx, srv, dropped.Entry(codec.FromMillis(nowMs))); err != nil {
		return fmt.Errorf("append dropped runner credentials entry: %w", err)
	}

	return nil
}

// keepFrom returns the FROM item of the copy of the control table spec from
// the schema previous into the restored schema live, with its WHERE clause. A
// handoff token and a job session name the runner of the claim of a live
// durable operation: the restored data can predate that runner, so the copy
// keeps the credential only while the restored schema holds its runner. A
// credential of a runner that the restored schema does not hold names no
// runner, and a later use must fail as unknown, never with a store error.
//
// A TOTP attempt names the factor of its person. The copy keeps the attempts
// of each person who has a factor in the restored schema, so the foreign key
// holds (see keepSelect).
func keepFrom(live, previous string, spec pgCopyTable) string {
	from := pgIdent(previous) + "." + spec.table

	if spec.table == "runner_handoff_tokens" || spec.table == "runner_sessions" {
		return from + " t WHERE EXISTS (SELECT 1 FROM " + pgIdent(live) + ".runners r WHERE r.id = t.runner_id)"
	}

	if spec.table == backup.TableTOTPAttempts {
		return from + " t WHERE " + stagedTOTPFactorOf(live, "t") + " IS NOT NULL"
	}

	return from
}

// keepSelect returns the select list of the copy of the control table spec
// into the restored schema live: the columns of spec, with the factor of a
// TOTP attempt named by stagedTOTPFactorOf. A reservation that names another
// factor ID is refused at its use, so the copy makes no attempt valid. A swap
// that keeps the access tables holds the live factors, so the copy changes no
// attempt there.
func keepSelect(live string, spec pgCopyTable) string {
	if spec.table != backup.TableTOTPAttempts {
		return strings.Join(spec.columns, ", ")
	}

	out := make([]string, 0, len(spec.columns))

	for _, column := range spec.columns {
		if column == pgColTOTPID {
			out = append(out, stagedTOTPFactorOf(live, "t"))

			continue
		}

		out = append(out, "t."+column)
	}

	return strings.Join(out, ", ")
}

// stagedTOTPFactorOf returns the SQL expression of the factor in the restored
// schema live of the person of the attempt row alias of the schema before
// the swap: the factor that the attempt names when the restored schema holds
// it for the same person, else the active factor of the person, else the
// pending one. The expression is NULL when the restored schema holds no
// factor of the person. alias is a fixed name of this file.
func stagedTOTPFactorOf(live, alias string) string {
	factors := pgIdent(live) + "." + backup.TableTOTPFactors

	return "COALESCE((SELECT f.id FROM " + factors + " f WHERE f.id = " + alias + ".totp_id AND f.person_id = " +
		alias + ".person_id), (SELECT f.id FROM " + factors + " f WHERE f.person_id = " + alias +
		".person_id ORDER BY f.pending, f.id LIMIT 1))"
}

// errNoColumnList reports a control table with no column list in the adapter.
var errNoColumnList = errors.New("control table has no column list")

// keptControlTables returns the column list of each table of
// backup.ControlTables that lives in the swapped schema, in the order of
// backup.ControlTables. The list is the same one that the SQLite adapter
// keeps, so a new control table cannot reach one dialect only. A control
// table with no column list is an error: the restore fails closed and does
// not drop the live rows of the table.
func keptControlTables() ([]pgCopyTable, error) {
	specs := make(map[string]pgCopyTable)
	for _, spec := range pgControlTables() {
		specs[spec.table] = spec
	}

	kept := make([]pgCopyTable, 0, len(backup.ControlTables))

	for _, table := range backup.ControlTables {
		if slices.Contains(controlSchemaTables, table) {
			continue
		}

		spec, ok := specs[table]
		if !ok {
			return nil, fmt.Errorf("keep control tables: %w: %s", errNoColumnList, table)
		}

		kept = append(kept, spec)
	}

	return kept, nil
}

// controlSchemaTables lists the tables of backup.ControlTables that live in
// the control schema. The swap never renames that schema, so the live rows
// stay with no copy.
//
//nolint:gochecknoglobals // A fixed table list, as backup.ControlTables is.
var controlSchemaTables = []string{
	backup.TableBackups,
	backup.TableRestores,
	backup.TableInstallation,
	backup.TableMaintenanceRevocations,
	backup.TableInstanceVersions,
	backup.TableAuditSigningKeys,
	backup.TableBootstrapTokens,
	backup.TableBootstrapTokenHashing,
	backup.TableStoreChecks,
}

// keepChainState replaces the audit chain state of the restored schema live
// with the row of the schema previous, in tx. The chain state is bookkeeping
// of this installation: a restore keeps the row of the target. The swap
// replaces the log, so the copy sets log_replaced: the server compares the
// restored log with the state, also after a crash. The copy keeps no
// migration: a new approval starts it again. The copy keeps
// entered_maintenance false: the chain enters maintenance mode again when it
// still waits. Every schema seeds the row, so a previous schema without it
// is audit.ErrChainStateMissing.
func keepChainState(ctx context.Context, tx pgx.Tx, live, previous string) error {
	if _, err := statementOf("DELETE FROM "+pgIdent(live)+".audit_chain_state").exec(ctx, tx); err != nil {
		return fmt.Errorf("keep audit chain state: %w", err)
	}

	const columns = "id, state, changed_at_ms, changed_by, pending, entered_maintenance, log_replaced, migrating_at_ms"

	keep := "INSERT INTO " + pgIdent(live) + ".audit_chain_state (" + columns + ")" +
		" SELECT id, state, changed_at_ms, changed_by, pending, false, true, 0 FROM " +
		pgIdent(previous) + ".audit_chain_state"

	tag, err := statementOf(keep).exec(ctx, tx)
	if err != nil {
		return fmt.Errorf("keep audit chain state: %w", err)
	}

	if tag.RowsAffected() == 0 {
		return fmt.Errorf("keep audit chain state: %w", audit.ErrChainStateMissing)
	}

	return nil
}

// hasStagingPrefix reports whether name is a staging schema: the prefix check
// keeps a programming error from swapping a live schema.
func hasStagingPrefix(name string) bool {
	return strings.HasPrefix(name, stagingSchemaPrefix)
}

// BumpFailoverVersions implements backup.Fencer: it increments the failover
// version of every namespace by one (ADR 38 decision 7) and returns the count
// of namespaces bumped, so leases and locks from before the restore stop
// working.
func (s *Store) BumpFailoverVersions(ctx context.Context) (int64, error) {
	n, err := s.queries.BumpFailoverVersions(ctx)
	if err != nil {
		return 0, fmt.Errorf("bump failover versions: %w", err)
	}

	return n, nil
}

// secondFactorStep runs the step of the second factors of a swap that
// replaces the access tables, in tx, before the copy of the control tables:
// it carries the live lock state of each person into the restored TOTP
// factors of the schema live and leaves the recovery codes of live empty.
// previous is the schema of the installation before the swap. It returns the
// record of the audit entries. The count of the removed recovery codes lives
// only here, never in keepControlTables, so a swap that keeps the access
// tables never counts or writes it.
func secondFactorStep(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, live, previous string,
) (backup.MFARestore, error) {
	// The lock holds every TOTP write and every recovery code write of the
	// installation before the swap out until the swap commits, so the reads
	// and the carry see the last committed rows.
	lock := "LOCK TABLE " + pgIdent(previous) + "." + backup.TableTOTPFactors + ", " + pgIdent(previous) + "." +
		backup.TableMFARecoveryCodes + " IN EXCLUSIVE MODE"
	if _, err := statementOf(lock).exec(ctx, tx); err != nil {
		return backup.MFARestore{}, fmt.Errorf("lock second-factor tables: %w", err)
	}

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return backup.MFARestore{}, err
	}

	if foreignErr := refuseForeignTOTPFactors(ctx, tx, live); foreignErr != nil {
		return backup.MFARestore{}, foreignErr
	}

	rec, err := readMFARestore(ctx, tx, mfaSchemas{live: live, previous: previous}, nowMs)
	if err != nil {
		return backup.MFARestore{}, err
	}

	carried, err := carryTOTPLocks(ctx, tx, live, previous)
	if err != nil {
		return backup.MFARestore{}, err
	}

	rec.Carried = backup.CarriedTOTPLocks{Factors: carried}

	cleared, err := clearRecoveryCodes(ctx, tx, live, previous)
	if err != nil {
		return backup.MFARestore{}, err
	}

	rec.Cleared = backup.ClearedRecoveryCodes{Codes: cleared}

	return rec, nil
}

// mfaSchemas names the schemas of the second-factor step: the restored
// schema live and the schema previous of the installation before the swap.
type mfaSchemas struct {
	live     string
	previous string
}

// readMFARestore reads, before the carry, what the swap does to the second
// factors: the restored factors that lose the disable of their person, the
// live factors with a lock or a disable whose person has no factor in the
// restored schema, and the live attempts of such a person. nowMs is the
// clock of the store.
func readMFARestore(ctx context.Context, tx pgx.Tx, in mfaSchemas, nowMs int64) (backup.MFARestore, error) {
	restored := pgIdent(in.live) + "." + backup.TableTOTPFactors
	before := pgIdent(in.previous) + "." + backup.TableTOTPFactors

	carriedDisables := "SELECT f.id, f.person_id FROM " + restored + " f WHERE NOT f.disabled AND EXISTS (" +
		"SELECT 1 FROM " + before + " l WHERE l.person_id = f.person_id AND l.disabled) ORDER BY f.id"
	endedDisables := "SELECT l.id, l.person_id FROM " + before + " l WHERE l.disabled AND NOT EXISTS (" +
		"SELECT 1 FROM " + restored + " f WHERE f.person_id = l.person_id) ORDER BY l.id"
	endedLocks := "SELECT COUNT(*) FROM " + before + " l WHERE NOT EXISTS (" +
		"SELECT 1 FROM " + restored + " f WHERE f.person_id = l.person_id)" +
		" AND (l.disabled OR l.locked_until_ms > $1 OR l.sign_in_locked_until_ms > $1)"
	droppedAttempts := "SELECT COUNT(*) FROM " + pgIdent(in.previous) + "." + backup.TableTOTPAttempts +
		" t WHERE " + stagedTOTPFactorOf(in.live, "t") + " IS NULL"

	var rec backup.MFARestore

	carried, err := factorPairsOf(ctx, tx, carriedDisables)
	if err != nil {
		return backup.MFARestore{}, err
	}

	for _, p := range carried {
		rec.CarriedDisables = append(rec.CarriedDisables, backup.CarriedTOTPDisable{FactorID: p[0], PersonID: p[1]})
	}

	ended, err := factorPairsOf(ctx, tx, endedDisables)
	if err != nil {
		return backup.MFARestore{}, err
	}

	for _, p := range ended {
		rec.EndedDisables = append(rec.EndedDisables, backup.EndedTOTPDisable{FactorID: p[0], PersonID: p[1]})
	}

	if err := statementOf(endedLocks).queryRow(ctx, tx, nowMs).Scan(&rec.Ended.Factors); err != nil {
		return backup.MFARestore{}, fmt.Errorf("count ended TOTP locks: %w", err)
	}

	if err := statementOf(droppedAttempts).queryRow(ctx, tx).Scan(&rec.Dropped.Attempts); err != nil {
		return backup.MFARestore{}, fmt.Errorf("count dropped TOTP attempts: %w", err)
	}

	return rec, nil
}

// factorPairsOf runs query in tx and returns the factor ID and the person ID
// of every row.
func factorPairsOf(ctx context.Context, tx pgx.Tx, query string) ([][2]string, error) {
	rows, err := statementOf(query).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read TOTP factors of the restore: %w", err)
	}

	defer rows.Close()

	var out [][2]string

	for rows.Next() {
		var pair [2]string

		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			return nil, fmt.Errorf("read TOTP factors of the restore: %w", err)
		}

		out = append(out, pair)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read TOTP factors of the restore: %w", err)
	}

	return out, nil
}

// refuseForeignTOTPFactors returns backup.ErrCorrupt, in tx, when the
// restored schema live holds a TOTP factor of a principal that is not a
// person, so that the swap rolls back. The calls that store a factor refuse
// such a principal, and a restore must not bring one in either. Defense in
// depth: the check of the column values of the backup reads one column and
// cannot see the kind of the principal; this check does not rely on it.
func refuseForeignTOTPFactors(ctx context.Context, tx pgx.Tx, live string) error {
	var n int64

	count := "SELECT COUNT(*) FROM " + pgIdent(live) + "." + backup.TableTOTPFactors + " AS f JOIN " +
		pgIdent(live) + "." + backup.TablePrincipals + " AS p ON p.id = f.person_id WHERE p.kind <> $1"
	if err := statementOf(count).queryRow(ctx, tx, string(principal.KindPerson)).Scan(&n); err != nil {
		return fmt.Errorf("count TOTP factors of other principals: %w", err)
	}

	if n > 0 {
		return fmt.Errorf("%d TOTP factors belong to a principal that is not a person: %w", n, backup.ErrCorrupt)
	}

	return nil
}

// carryTOTPLocks copies the live lock state of each person of the schema
// previous into each restored factor of the same person in the schema live,
// in tx, and keeps the stricter value of each field: the higher failure
// counts and last step, the later lock ends, and the disable when either side
// holds it. The match is by person, not by factor ID: the state of all live
// factors of the person counts, so a lock carries over also when the factor
// IDs differ. A restore never makes a used step valid again and never ends a
// lock while the restored schema holds a factor of the person. It returns the
// count of the restored factors that it changed.
func carryTOTPLocks(ctx context.Context, tx pgx.Tx, live, previous string) (int64, error) {
	carry := "UPDATE " + pgIdent(live) + "." + backup.TableTOTPFactors + " AS f SET" +
		" failures = GREATEST(f.failures, l.failures)," +
		" locked_until_ms = GREATEST(f.locked_until_ms, l.locked_until_ms)," +
		" disabled = f.disabled OR l.disabled," +
		" last_step = GREATEST(f.last_step, l.last_step)," +
		" sign_in_failures = GREATEST(f.sign_in_failures, l.sign_in_failures)," +
		" sign_in_locked_until_ms = GREATEST(f.sign_in_locked_until_ms, l.sign_in_locked_until_ms)" +
		" FROM (SELECT person_id, max(failures) AS failures, max(locked_until_ms) AS locked_until_ms," +
		" bool_or(disabled) AS disabled, max(last_step) AS last_step, max(sign_in_failures) AS sign_in_failures," +
		" max(sign_in_locked_until_ms) AS sign_in_locked_until_ms FROM " + pgIdent(previous) + "." +
		backup.TableTOTPFactors + " GROUP BY person_id) AS l" +
		" WHERE l.person_id = f.person_id AND (l.failures > f.failures OR l.locked_until_ms > f.locked_until_ms" +
		" OR (l.disabled AND NOT f.disabled) OR l.last_step > f.last_step" +
		" OR l.sign_in_failures > f.sign_in_failures OR l.sign_in_locked_until_ms > f.sign_in_locked_until_ms)"

	tag, err := statementOf(carry).exec(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("carry TOTP locks: %w", err)
	}

	return tag.RowsAffected(), nil
}

// clearRecoveryCodes leaves the recovery codes of the restored schema live
// empty, in tx, and returns the count of the codes of the schema previous
// that the swap removes. A backup carries no recovery code, so a code of an
// older backup never becomes valid again.
func clearRecoveryCodes(ctx context.Context, tx pgx.Tx, live, previous string) (int64, error) {
	var n int64

	count := "SELECT COUNT(*) FROM " + pgIdent(previous) + "." + backup.TableMFARecoveryCodes
	if err := statementOf(count).queryRow(ctx, tx).Scan(&n); err != nil {
		return 0, fmt.Errorf("count live recovery codes: %w", err)
	}

	// Defense in depth: the staging schema loads only the tables of a backup,
	// and a backup carries no recovery code. This delete stays so that a
	// staged schema that holds codes cannot make them valid. It does not rely
	// on the stage.
	if _, err := statementOf("DELETE FROM "+pgIdent(live)+"."+backup.TableMFARecoveryCodes).exec(ctx, tx); err != nil {
		return 0, fmt.Errorf("clear restored recovery codes: %w", err)
	}

	return n, nil
}

// keepRecoveryCodes copies the live recovery codes into the staged schema, in
// tx, for a swap that keeps the access tables. That swap keeps the principals
// of the live schema, so each code keeps its person. A code whose person the
// staged schema does not hold fails the foreign key, and the swap fails
// closed.
func keepRecoveryCodes(ctx context.Context, tx pgx.Tx, live, staging string) error {
	keep := "INSERT INTO " + pgIdent(staging) + "." + backup.TableMFARecoveryCodes + " (person_id, digest)" +
		" SELECT person_id, digest FROM " + pgIdent(live) + "." + backup.TableMFARecoveryCodes

	if _, err := statementOf(keep).exec(ctx, tx); err != nil {
		return keepAccessError("keep recovery codes", err)
	}

	return nil
}

// appendMFARestore appends the audit entries of rec in srv, the locked server
// audit transaction of the swap, after the copy of the control tables. It
// writes no entry for an empty record. The entries follow the chain state
// that the swap kept.
func appendMFARestore(ctx context.Context, srv serverAuditTx, rec backup.MFARestore) error {
	if rec.Empty() {
		return nil
	}

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return err
	}

	entries := rec.Entries(codec.FromMillis(nowMs))

	for i := range entries {
		if _, err := appendServerEntry(ctx, srv, entries[i]); err != nil {
			return fmt.Errorf("append second-factor restore entry: %w", err)
		}
	}

	return nil
}
