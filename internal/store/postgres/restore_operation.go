package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// The schema names of the areas of a restore that runs as a durable
// operation. A staging area is restore_stage_<id>_<token>, and the old live
// schema after the swap is restore_prev_<id>, where <id> is the restore ID
// without its prefix. Each name holds letters, digits and underscores only.
const (
	areaPrefix     = stagingSchemaPrefix
	previousPrefix = "restore_prev_"
	restoreIDHead  = "rst-"
)

// areaPattern matches the name of a staging area of a restore, and no other
// staging schema: an older staging schema has 16 hex digits after the
// prefix.
var areaPattern = regexp.MustCompile(`^` + areaPrefix + `([a-z2-7]{20})_([1-9]\d{0,18})$`)

// cleanSchemaPattern matches each schema name that the cleanup of a restore
// drops: a staging area, the control schema of a staging area, and a
// previous schema. It is an allowlist of the full name, not of a prefix.
var cleanSchemaPattern = regexp.MustCompile(`^(?:` + areaPrefix + `[a-z2-7]{20}_[1-9]\d{0,18}(?:_control)?|` +
	previousPrefix + `[a-z2-7]{20})$`)

// areaSchema returns the schema of the staging area a. It checks a again,
// so a value that the service did not build never reaches a schema name.
func areaSchema(a backup.StagingArea) (string, error) {
	// Defense in depth: the service builds each area with NewStagingArea;
	// this check stays so that no caller of the port can put another value
	// into a schema name. The quoting of pgIdent does not rely on it.
	checked, err := backup.NewStagingArea(a.Restore, a.Token)
	if err != nil {
		return "", err
	}

	return areaPrefix + strings.TrimPrefix(checked.Restore.String(), restoreIDHead) + "_" +
		strconv.FormatInt(checked.Token, 10), nil
}

// previousSchemaOf returns the schema that holds the old live data of
// restore id after its swap.
func previousSchemaOf(id backup.RestoreID) (string, error) {
	checked, err := backup.ParseRestoreID(id.String())
	if err != nil {
		return "", err
	}

	return previousPrefix + strings.TrimPrefix(checked.String(), restoreIDHead), nil
}

// parseAreaSchema returns the area of the schema name, and false for any
// name that areaSchema does not make.
func parseAreaSchema(name string) (backup.StagingArea, bool) {
	m := areaPattern.FindStringSubmatch(name)
	if m == nil {
		return backup.StagingArea{Restore: "", Token: 0}, false
	}

	token, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return backup.StagingArea{Restore: "", Token: 0}, false
	}

	area, err := backup.NewStagingArea(backup.RestoreID(restoreIDHead+m[1]), token)

	return area, err == nil
}

// ownsRestore returns durable.ErrClaimLost unless the operation of f is the
// operation that runs restore id.
func ownsRestore(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID) error {
	op, err := q.GetDurableOperation(ctx, string(f.Operation))
	if err != nil {
		return fmt.Errorf("select operation of the fence: %w", err)
	}

	if op.Kind != string(backup.RestoreOperationKind) || op.StartKey != backup.RestoreOperationKey(id) {
		return durable.ErrClaimLost
	}

	return nil
}

// fencedRestore checks f, and that its operation runs restore id, in the
// transaction of q. It returns the row of the operation and the time of the
// store clock.
func fencedRestore(
	ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID,
) (db.DurableOperation, int64, error) {
	row, now, err := checkStep(ctx, q, f)
	if err != nil {
		return row, now, err
	}

	// Defense in depth: the fence checked above is live, but it must belong
	// to the operation of this restore. The service passes the right fence;
	// this check stays so that no caller can write the row of one restore
	// under the claim of another operation.
	if ownErr := ownsRestore(ctx, q, f, id); ownErr != nil {
		return row, now, ownErr
	}

	return row, now, nil
}

// recordedRestore checks f as fencedRestore does, and records the step of f
// with no result, in the transaction of q.
func recordedRestore(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID) error {
	row, now, err := fencedRestore(ctx, q, f, id)
	if err != nil {
		return err
	}

	return insertStep(ctx, q, stepAt{row: row, now: now}, f, nil)
}

// recordedRestoreWith checks f as fencedRestore does, and records the step of
// f with result, in the transaction of q.
func recordedRestoreWith(
	ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID, result []byte,
) error {
	row, now, err := fencedRestore(ctx, q, f, id)
	if err != nil {
		return err
	}

	return insertStep(ctx, q, stepAt{row: row, now: now}, f, result)
}

// runningRestore returns the state and the maintenance flag of the running
// restore id in the transaction of q: ErrRestoreNotFound when it does not
// exist, and ErrRestoreNotRunning when it ended.
func runningRestore(ctx context.Context, q *db.Queries, id backup.RestoreID) (db.GetRestoreMaintenanceRow, error) {
	row, err := q.GetRestoreMaintenance(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GetRestoreMaintenanceRow{}, backup.ErrRestoreNotFound
	}

	if err != nil {
		return db.GetRestoreMaintenanceRow{}, fmt.Errorf("select restore: %w", err)
	}

	if row.State != string(backup.RestoreChecking) && row.State != string(backup.RestoreApplying) {
		return db.GetRestoreMaintenanceRow{}, backup.ErrRestoreNotRunning
	}

	return row, nil
}

// StartRestore implements backup.RestoreOperations.
func (s *Store) StartRestore(ctx context.Context, r backup.RestoreRecord, start durable.StartRequest) error {
	report, err := restoreStartReport(r, start)
	if err != nil {
		return err
	}

	return s.inControlTx(ctx, func(q *db.Queries) error {
		// The exclusive form of the lease lock, before the insert of the
		// checking row: a take that the lock ordered before this start sees
		// the row, and a later take waits for this start.
		if err := q.LockBlobDeleteLeaseExclusive(ctx, blobDeleteLockClass); err != nil {
			return fmt.Errorf("lock the blob delete leases: %w", err)
		}

		return insertRestoreWithOperation(ctx, q, r, start, report)
	})
}

// restoreStartReport checks the start of restore r with its operation start,
// and returns the encoded dev report of r.
func restoreStartReport(r backup.RestoreRecord, start durable.StartRequest) (string, error) {
	if err := start.Validate(); err != nil {
		return "", fmt.Errorf("start restore %s: %w", r.ID, err)
	}

	if _, err := backup.ParseRestoreID(r.ID.String()); err != nil {
		return "", fmt.Errorf("start restore: %w", err)
	}

	// Defense in depth: the service builds the request from the restore ID.
	// This check stays so that no caller can start the row of one restore
	// with the operation of another kind or key.
	if start.Key != backup.RestoreOperationKey(r.ID) || start.Kind != backup.RestoreOperationKind {
		return "", fmt.Errorf("start restore %s: operation %q of kind %q: %w",
			r.ID, start.Key, start.Kind, durable.ErrKeyConflict)
	}

	if r.DevReport == nil {
		return "", nil
	}

	return codec.EncodeDevReport(*r.DevReport)
}

// insertRestoreWithOperation inserts the row of restore r and its operation
// start in the transaction of q.
func insertRestoreWithOperation(
	ctx context.Context, q *db.Queries, r backup.RestoreRecord, start durable.StartRequest, report string,
) error {
	n, err := q.InsertRestore(ctx, db.InsertRestoreParams{
		ID:          r.ID.String(),
		BackupID:    r.BackupID.String(),
		RequestedBy: r.RequestedBy,
		StartedAtMs: codec.Millis(r.StartedAt),
		DevReport:   report,
	})
	if err != nil {
		return fmt.Errorf("insert restore: %w", err)
	}

	if n == 0 {
		if _, getErr := q.GetRestoreMaintenance(ctx, r.ID.String()); getErr == nil {
			return backup.ErrRestoreExists
		}

		return backup.ErrRestoreRunning
	}

	_, created, err := startOperation(ctx, q, start)
	if err != nil {
		return err
	}

	if !created {
		// A new row needs a new operation: a taken key is a start of
		// another restore.
		return fmt.Errorf("start restore operation %q: %w", start.Key, durable.ErrKeyConflict)
	}

	return nil
}

// RecordRestoreReport implements backup.RestoreOperations.
func (s *Store) RecordRestoreReport(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, report backup.DevStripReport,
) error {
	text, err := codec.EncodeDevReport(report)
	if err != nil {
		return err
	}

	return s.inControlTx(ctx, func(q *db.Queries) error {
		if err := recordedRestore(ctx, q, f, id); err != nil {
			return err
		}

		if _, err := runningRestore(ctx, q, id); err != nil {
			return err
		}

		params := db.SetRestoreDevReportParams{DevReport: text, ID: id.String()}
		if _, err := q.SetRestoreDevReport(ctx, params); err != nil {
			return fmt.Errorf("store restore dev report: %w", err)
		}

		return nil
	})
}

// SetRestoreMaintenance implements backup.RestoreOperations.
func (s *Store) SetRestoreMaintenance(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, expected, next maintenance.State,
) error {
	_, err := s.setStateIfWithin(ctx, expected, next, func(q *db.Queries) error {
		row, err := fencedMaintenance(ctx, q, f, id)
		if err != nil {
			return err
		}

		if next == maintenance.StateNormal {
			return endMaintenanceStay(ctx, q, id, row)
		}

		if expected == maintenance.StateMaintenance {
			inherited, joinErr := inheritMaintenance(ctx, q, row)
			if joinErr != nil || !inherited {
				return joinErr
			}
		}

		// The write of the state comes after this one, in this transaction and
		// under its lock, and it counts this entry.
		return storeMaintenanceStay(ctx, q, db.SetRestoreMaintenanceEnteredParams{
			MaintenanceEntered: true, MaintenanceEntry: row.MaintenanceEntries + 1,
			MaintenanceLeaves: row.MaintenanceLeaves, ID: id.String(),
		})
	})

	return err
}

// LeaveRestoreMaintenance implements backup.RestoreOperations.
func (s *Store) LeaveRestoreMaintenance(ctx context.Context, f durable.StepFence, id backup.RestoreID) error {
	return s.leaveWithin(ctx, func(q *db.Queries) error {
		row, err := fencedMaintenance(ctx, q, f, id)
		if err != nil {
			return err
		}

		return endMaintenanceStay(ctx, q, id, row)
	})
}

// fencedMaintenance checks the fence f of the running restore id, and reads
// its stay in maintenance mode with the state of the installation, in the
// transaction of q.
func fencedMaintenance(
	ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID,
) (db.GetRestoreMaintenanceRow, error) {
	if _, _, err := fencedRestore(ctx, q, f, id); err != nil {
		return db.GetRestoreMaintenanceRow{}, err
	}

	return runningRestore(ctx, q, id)
}

// holdsMaintenance reports whether the restore of row holds the maintenance
// mode that is on: it entered the mode, and the mode did not end since.
func holdsMaintenance(row db.GetRestoreMaintenanceRow) bool {
	return row.MaintenanceEntered && row.SameStay
}

// endsMaintenance reports whether the restore of row can end the maintenance
// mode that is on: it holds the mode, and no other entry came after its entry.
// A later caller has the answer that the mode is on, so the mode stays.
func endsMaintenance(row db.GetRestoreMaintenanceRow) bool {
	return holdsMaintenance(row) && row.MaintenanceEntry == row.MaintenanceEntries
}

// endMaintenanceStay records that the restore id does not hold maintenance
// mode any more, before the state changes to normal.
func endMaintenanceStay(
	ctx context.Context,
	q *db.Queries,
	id backup.RestoreID,
	row db.GetRestoreMaintenanceRow,
) error {
	if !endsMaintenance(row) {
		return fmt.Errorf("restore %s cannot end maintenance mode: %w", id, maintenance.ErrStateChanged)
	}

	return storeMaintenanceStay(ctx, q, db.SetRestoreMaintenanceEnteredParams{
		MaintenanceEntered: false, MaintenanceEntry: row.MaintenanceEntry,
		MaintenanceLeaves: row.MaintenanceLeaves, ID: id.String(),
	})
}

// storeMaintenanceStay stores the stay in maintenance mode of one running
// restore.
func storeMaintenanceStay(ctx context.Context, q *db.Queries, stay db.SetRestoreMaintenanceEnteredParams) error {
	if _, err := q.SetRestoreMaintenanceEntered(ctx, stay); err != nil {
		return fmt.Errorf("store the maintenance flag of restore %s: %w", stay.ID, err)
	}

	return nil
}

// ConfirmRestoreMaintenance implements backup.RestoreOperations.
func (s *Store) ConfirmRestoreMaintenance(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, want maintenance.State, canceled []string,
) (bool, error) {
	var entered bool

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		row, now, err := checkStep(ctx, q, f)
		if err != nil {
			return err
		}

		if ownErr := ownsRestore(ctx, q, f, id); ownErr != nil {
			return ownErr
		}

		entered, err = confirmedMaintenance(ctx, q, id, want)
		if err != nil {
			return err
		}

		result, err := backup.EncodeRestoreMaintenance(backup.RestoreMaintenanceResult{
			Entered: entered, Canceled: canceled, Token: f.Token,
		})
		if err != nil {
			return err
		}

		return insertStep(ctx, q, stepAt{row: row, now: now}, f, result)
	})
	if err != nil {
		return false, err
	}

	return entered, nil
}

// confirmedMaintenance checks that the restore id runs and that the installation
// is in the state want. It reports whether the restore entered maintenance mode,
// or took the mode over from an earlier restore. It records the stay of the
// restore with the count of the ends of maintenance mode, which the swap
// compares with the live count.
func confirmedMaintenance(
	ctx context.Context, q *db.Queries, id backup.RestoreID, want maintenance.State,
) (bool, error) {
	restore, err := runningRestore(ctx, q, id)
	if err != nil {
		return false, err
	}

	if maintenance.State(restore.InstallationState) != want {
		return false, fmt.Errorf("installation state is not %q: %w", want, maintenance.ErrStateChanged)
	}

	entered := holdsMaintenance(restore)

	// The row holds the state and the count of the leaves of one snapshot.
	// The swap compares the count, so a leave after this read stops it.
	stay := db.SetRestoreMaintenanceEnteredParams{
		MaintenanceEntered: entered, MaintenanceEntry: restore.MaintenanceEntry,
		MaintenanceLeaves: restore.MaintenanceLeaves, ID: id.String(),
	}
	if err := storeMaintenanceStay(ctx, q, stay); err != nil {
		return false, err
	}

	return entered, nil
}

// inheritMaintenance runs under the lock of the join, before the state write
// counts it. The unchecked restore can pass its stay on only if it still owns
// the last entry. An operator who joins after this write gets a later entry,
// even if the restore has not confirmed the step yet.
func inheritMaintenance(
	ctx context.Context, q *db.Queries, restore db.GetRestoreMaintenanceRow,
) (bool, error) {
	kept, found, err := uncheckedRow(ctx, q)
	if err != nil || !found || !kept.entered {
		return false, err
	}

	n, err := q.JoinUncheckedRestore(ctx, db.JoinUncheckedRestoreParams{
		ID:                kept.id.String(),
		MaintenanceEntry:  restore.MaintenanceEntries,
		MaintenanceLeaves: restore.MaintenanceLeaves,
	})
	if err != nil {
		return false, fmt.Errorf("join unchecked restore: %w", err)
	}

	return n == 1, nil
}

// MarkRestoreApplying implements backup.RestoreOperations.
func (s *Store) MarkRestoreApplying(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, preBackupID backup.ID, result []byte,
) error {
	return s.inControlTx(ctx, func(q *db.Queries) error {
		// The exclusive form of the lease lock, before the write that moves
		// the row to applying: a take that the lock ordered before this
		// write sees the row, and a later take waits for this write.
		if err := q.LockBlobDeleteLeaseExclusive(ctx, blobDeleteLockClass); err != nil {
			return fmt.Errorf("lock the blob delete leases: %w", err)
		}

		if err := recordedRestoreWith(ctx, q, f, id, result); err != nil {
			return err
		}

		n, err := q.MarkRestoreApplying(ctx, db.MarkRestoreApplyingParams{
			PreBackupID: preBackupID.String(),
			ID:          id.String(),
		})
		if err != nil {
			return fmt.Errorf("mark restore applying: %w", err)
		}

		if n == 0 {
			if _, err := runningRestore(ctx, q, id); err != nil {
				return err
			}

			return backup.ErrRestoreNotRunning
		}

		return nil
	})
}

// RecordRestoreEvent implements backup.RestoreOperations.
func (s *Store) RecordRestoreEvent(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, object string,
) error {
	// Defense in depth: AddRestoreEvent checks the object in the
	// transaction too; this check stays so that no query runs for an object
	// that cannot be stored.
	if err := backup.ValidateRestoreEvent(object); err != nil {
		return err
	}

	return s.inControlTx(ctx, func(q *db.Queries) error {
		if _, _, err := fencedRestore(ctx, q, f, id); err != nil {
			return err
		}

		row, err := q.GetRestoreAuditEvents(ctx, id.String())
		if errors.Is(err, pgx.ErrNoRows) {
			return backup.ErrRestoreNotFound
		}

		if err != nil {
			return fmt.Errorf("select restore audit events: %w", err)
		}

		if row.State != string(backup.RestoreChecking) && row.State != string(backup.RestoreApplying) {
			return backup.ErrRestoreNotRunning
		}

		events, changed, err := backup.AddRestoreEvent(row.AuditEvents, object)
		if err != nil || !changed {
			return err
		}

		params := db.SetRestoreAuditEventsParams{AuditEvents: events, ID: id.String()}
		if _, err := q.SetRestoreAuditEvents(ctx, params); err != nil {
			return fmt.Errorf("store restore audit events: %w", err)
		}

		return nil
	})
}

// DeferRestoreCleanup implements backup.RestoreOperations.
func (s *Store) DeferRestoreCleanup(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, wait string, entries []audit.Entry,
) (int, error) {
	// Defense in depth: the service passes a valid ID, reason and entries;
	// these checks stay so that no caller stores a reason outside the bounds,
	// a count of entries other than two, or an audit entry that is not valid.
	// They do not rely on the service.
	if err := backup.ValidateCleanupDeferral(id, wait, entries); err != nil {
		return 0, err
	}

	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return 0, err
		}
	}

	var count int

	err := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		var (
			changed  bool
			deferErr error
		)

		count, changed, deferErr = countCleanupWait(ctx, tx.q, f, id, wait)
		if deferErr != nil || !changed {
			return deferErr
		}

		return appendCleanupEntries(ctx, tx, count, entries)
	})
	if err != nil {
		return 0, err
	}

	return count, nil
}

// appendCleanupEntries appends entries[0] when count is 1 and entries[1]
// when count is MaxCleanupDeferrals, in the transaction of tx.
func appendCleanupEntries(ctx context.Context, tx serverAuditTx, count int, entries []audit.Entry) error {
	if count == 1 {
		if _, err := appendServerEntry(ctx, tx, entries[0]); err != nil {
			return err
		}
	}

	if count == backup.MaxCleanupDeferrals {
		if _, err := appendServerEntry(ctx, tx, entries[1]); err != nil {
			return err
		}
	}

	return nil
}

// countCleanupWait counts one cleanup wait of the applying restore id under
// the fence f and stores wait, in the transaction of q. It returns the new
// count and true, or the count and false when the count is at
// MaxCleanupDeferrals already: that count stays as it is.
func countCleanupWait(
	ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID, wait string,
) (int, bool, error) {
	if _, _, err := fencedRestore(ctx, q, f, id); err != nil {
		return 0, false, err
	}

	if _, err := runningRestore(ctx, q, id); err != nil {
		return 0, false, err
	}

	row, err := q.GetRestore(ctx, id.String())
	if err != nil {
		return 0, false, fmt.Errorf("select restore: %w", err)
	}

	if row.State != string(backup.RestoreApplying) {
		return 0, false, backup.ErrRestoreNotRunning
	}

	if row.CleanupDeferrals >= backup.MaxCleanupDeferrals {
		return int(row.CleanupDeferrals), false, nil
	}

	next, err := deferCleanupRow(ctx, q, id, wait)
	if err != nil {
		return 0, false, err
	}

	return next, true, nil
}

// deferCleanupRow runs the DeferRestoreCleanup query for the applying restore
// id and returns the new count. It returns backup.ErrRestoreNotRunning when
// no applying row matches, for example when the state of the restore changed
// after the read of countCleanupWait.
func deferCleanupRow(ctx context.Context, q *db.Queries, id backup.RestoreID, wait string) (int, error) {
	next, err := q.DeferRestoreCleanup(ctx, db.DeferRestoreCleanupParams{
		MaxDeferrals: backup.MaxCleanupDeferrals,
		Wait:         wait,
		ID:           id.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, backup.ErrRestoreNotRunning
	}

	if err != nil {
		return 0, fmt.Errorf("count the cleanup wait of restore %s: %w", id, err)
	}

	return int(next), nil
}

// CountRestoreSwap implements backup.RestoreOperations.
func (s *Store) CountRestoreSwap(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) (int, error) {
	// Defense in depth: the service passes a valid ID and entries; these
	// checks stay so that no caller passes a count of entries other than two,
	// or an audit entry that is not valid. They do not rely on the service.
	if err := backup.ValidateSwapTry(id, entries); err != nil {
		return 0, err
	}

	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return 0, err
		}
	}

	var earlier int

	err := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		var (
			changed  bool
			countErr error
		)

		earlier, changed, countErr = countSwapTry(ctx, tx.q, f, id)
		if countErr != nil || !changed {
			return countErr
		}

		return appendSwapTryEntries(ctx, tx, earlier, entries)
	})
	if err != nil {
		return 0, err
	}

	return earlier, nil
}

// appendSwapTryEntries appends entries[0] when earlier is 1 and entries[1]
// when earlier is MaxSwapRollbacks, in the transaction of tx.
func appendSwapTryEntries(ctx context.Context, tx serverAuditTx, earlier int, entries []audit.Entry) error {
	if earlier == 1 {
		if _, err := appendServerEntry(ctx, tx, entries[0]); err != nil {
			return err
		}
	}

	if earlier == backup.MaxSwapRollbacks {
		if _, err := appendServerEntry(ctx, tx, entries[1]); err != nil {
			return err
		}
	}

	return nil
}

// countSwapTry counts one swap try of the applying restore id under the
// fence f, in the transaction of q. It returns the count of the tries before
// it and true, or that count and false when the count is at its limit
// already: that count stays as it is.
func countSwapTry(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID) (int, bool, error) {
	if _, _, err := fencedRestore(ctx, q, f, id); err != nil {
		return 0, false, err
	}

	row, err := q.GetRestoreSwapTries(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, backup.ErrRestoreNotFound
	}

	if err != nil {
		return 0, false, fmt.Errorf("select restore: %w", err)
	}

	if row.State != string(backup.RestoreApplying) {
		return 0, false, backup.ErrRestoreNotRunning
	}

	if row.SwapTries > backup.MaxSwapRollbacks {
		return int(row.SwapTries), false, nil
	}

	next, err := q.CountRestoreSwap(ctx, db.CountRestoreSwapParams{
		MaxTries: backup.MaxSwapRollbacks + 1, ID: id.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, backup.ErrRestoreNotRunning
	}

	if err != nil {
		return 0, false, fmt.Errorf("count the swap try of restore %s: %w", id, err)
	}

	return int(next) - 1, true, nil
}

// CheckRestoreFence implements backup.RestoreOperations.
func (s *Store) CheckRestoreFence(ctx context.Context, f durable.StepFence, id backup.RestoreID) error {
	return s.inControlTx(ctx, func(q *db.Queries) error {
		if _, _, err := fencedRestore(ctx, q, f, id); err != nil {
			return err
		}

		_, err := runningRestore(ctx, q, id)

		return err
	})
}

// RestoreEvents implements backup.RestoreOperations.
func (s *Store) RestoreEvents(ctx context.Context, id backup.RestoreID) ([]string, error) {
	row, err := s.queries.GetRestoreAuditEvents(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, backup.ErrRestoreNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("select restore audit events: %w", err)
	}

	return backup.DecodeRestoreEvents(row.AuditEvents)
}

// RestoreMaintenanceEntered implements backup.RestoreOperations.
func (s *Store) RestoreMaintenanceEntered(ctx context.Context, id backup.RestoreID) (bool, error) {
	row, err := s.queries.GetRestoreMaintenance(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return false, backup.ErrRestoreNotFound
	}

	if err != nil {
		return false, fmt.Errorf("select restore: %w", err)
	}

	return row.MaintenanceEntered, nil
}

// HoldsRestoreMaintenance implements backup.RestoreOperations.
func (s *Store) HoldsRestoreMaintenance(ctx context.Context, id backup.RestoreID) (bool, error) {
	row, err := s.queries.GetRestoreMaintenance(ctx, id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return false, backup.ErrRestoreNotFound
	}

	if err != nil {
		return false, fmt.Errorf("select restore: %w", err)
	}

	return holdsMaintenance(row), nil
}

// UncheckedRestore implements backup.RestoreOperations.
func (s *Store) UncheckedRestore(ctx context.Context) (backup.RestoreID, bool, error) {
	row, found, err := uncheckedRow(ctx, s.queries)
	if err != nil || !found || row.running {
		return "", false, err
	}

	return row.id, true, nil
}

// LeaveUncheckedRestore implements backup.RestoreOperations.
func (s *Store) LeaveUncheckedRestore(ctx context.Context, id backup.RestoreID, entry audit.Entry) error {
	if err := validServerEntry(entry); err != nil {
		return err
	}

	return runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		// The same lock as for each other change of the installation state, and
		// before any row, so that this leave and a restore cannot deadlock.
		lockErr := lockWritesExclusive(ctx, tx.q, s.stateLockWait, lockTimeoutError(maintenance.StateNormal))
		if lockErr != nil {
			return lockErr
		}

		if err := leaveUnchecked(ctx, tx.q, id); err != nil {
			return err
		}

		_, err := appendServerEntry(ctx, tx, entry)

		return err
	})
}

// leaveUnchecked moves the installation to normal operation and clears the
// mark of the restore id, in the transaction of q. The move comes first: it
// locks the state row, so the read after it sees the end of every restore that
// committed before, and a restore that ends later finds the new state.
func leaveUnchecked(ctx context.Context, q *db.Queries, id backup.RestoreID) error {
	// Defense in depth: the service reads the hold of the server too. This check
	// stays, because a change of the audit chain can start to wait after that
	// read, and it reads the wait in the transaction of the leave.
	if err := checkNoChainWait(ctx, q); err != nil {
		return err
	}

	_, err := q.SetInstallationStateIf(ctx, db.SetInstallationStateIfParams{
		Next: string(maintenance.StateNormal), Expected: string(maintenance.StateMaintenance),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("installation is not in maintenance mode: %w", maintenance.ErrStateChanged)
	}

	if err != nil {
		return fmt.Errorf("leave the maintenance mode of restore %s: %w", id, maintenance.ErrUnavailable)
	}

	keeper, found, err := uncheckedRow(ctx, q)

	switch {
	case err != nil:
		return err
	case !found:
		return maintenance.ErrNoUncheckedRestore
	case keeper.id != id || keeper.running:
		return keeper.refusal()
	}

	if err := q.ClearAuditChainMaintenanceNote(ctx); err != nil {
		return fmt.Errorf("clear the maintenance note of the audit chain: %w", maintenance.ErrUnavailable)
	}

	return clearUnchecked(ctx, q)
}

// restoreSwapRecord is the record of the swap step of one restore.
type restoreSwapRecord struct {
	at      stepAt
	fence   durable.StepFence
	restore backup.RestoreID
	result  []byte
}

// recordSwap records the swap step s and marks the data of its restore as not
// checked, in the transaction of q that makes the data live.
func recordSwap(ctx context.Context, q *db.Queries, s restoreSwapRecord) error {
	if err := markUnchecked(ctx, q, s.restore); err != nil {
		return err
	}

	return insertStep(ctx, q, s.at, s.fence, s.result)
}

// markUnchecked marks the running restore id: the transaction of q makes its
// data live, and no check of that data ran yet.
func markUnchecked(ctx context.Context, q *db.Queries, id backup.RestoreID) error {
	n, err := q.MarkRestoreUnchecked(ctx, id.String())
	if err != nil {
		return fmt.Errorf("mark the data of restore %s as not checked: %w", id, err)
	}

	if n == 0 {
		return backup.ErrRestoreNotRunning
	}

	return nil
}

// clearUnchecked clears the marks of the restores with unchecked data.
func clearUnchecked(ctx context.Context, q *db.Queries) error {
	if _, err := q.ClearUncheckedRestores(ctx); err != nil {
		return fmt.Errorf("clear the marks of unchecked restores: %w", maintenance.ErrUnavailable)
	}

	return nil
}

// refuseUnchecked returns an *maintenance.UncheckedRestoreError when a restore
// keeps maintenance mode. The caller moved the state to normal in the
// transaction of q before, for the reason that leaveUnchecked gives.
func refuseUnchecked(ctx context.Context, q *db.Queries) error {
	keeper, found, err := uncheckedRow(ctx, q)
	if err != nil {
		return err
	}

	if found {
		return keeper.refusal()
	}

	return nil
}

// AppendRestoreAudit implements backup.RestoreOperations.
func (s *Store) AppendRestoreAudit(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) ([]audit.Entry, error) {
	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return nil, err
		}
	}

	var stored []audit.Entry

	err := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		var appendErr error

		stored, appendErr = appendRestoreEntries(ctx, tx, f, id, entries)

		return appendErr
	})
	if err != nil {
		return nil, err
	}

	return stored, nil
}

// PassRestoreChecks implements backup.RestoreOperations.
func (s *Store) PassRestoreChecks(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) error {
	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return err
		}
	}

	return runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		if _, err := appendRestoreEntries(ctx, tx, f, id, entries); err != nil {
			return err
		}

		return clearUnchecked(ctx, tx.q)
	})
}

// PassRestoreChecksUnaudited implements backup.RestoreOperations.
func (s *Store) PassRestoreChecksUnaudited(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, result []byte,
) error {
	return s.inControlTx(ctx, func(q *db.Queries) error {
		if err := recordedRestoreWith(ctx, q, f, id, result); err != nil {
			return err
		}

		if err := applyingRestore(ctx, q, id); err != nil {
			return err
		}

		return clearUnchecked(ctx, q)
	})
}

// applyingRestore returns backup.ErrRestoreNotRunning unless the restore id is
// applying.
func applyingRestore(ctx context.Context, q *db.Queries, id backup.RestoreID) error {
	row, err := runningRestore(ctx, q, id)
	if err != nil {
		return err
	}

	if row.State != string(backup.RestoreApplying) {
		return backup.ErrRestoreNotRunning
	}

	return nil
}

// appendRestoreEntries appends entries to the audit log of the installation
// and records the step of f, in the locked transaction tx. The transaction
// took the lock of the scope @server first, so the appends form one sequence
// and no lock order can deadlock.
func appendRestoreEntries(
	ctx context.Context, tx serverAuditTx, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) ([]audit.Entry, error) {
	result := backup.RestoreAuditResult(entries)
	if err := recordedRestoreWith(ctx, tx.q, f, id, result); err != nil {
		return nil, err
	}

	if err := applyingRestore(ctx, tx.q, id); err != nil {
		return nil, err
	}

	return appendServerEntries(ctx, tx, entries)
}

// appendServerEntries appends entries, in order, in the locked transaction tx.
func appendServerEntries(ctx context.Context, tx serverAuditTx, entries []audit.Entry) ([]audit.Entry, error) {
	stored := make([]audit.Entry, 0, len(entries))

	for i := range entries {
		got, appendErr := appendServerEntry(ctx, tx, entries[i])
		if appendErr != nil {
			return nil, appendErr
		}

		stored = append(stored, got)
	}

	return stored, nil
}

// FinishRestore implements backup.RestoreOperations.
func (s *Store) FinishRestore(
	ctx context.Context, f durable.StepFence, end backup.RestoreEnd,
) (backup.RestoreRecord, error) {
	if end.State != backup.RestoreSucceeded && end.State != backup.RestoreFailed {
		return backup.RestoreRecord{}, backup.ErrRestoreNotRunning
	}

	if err := validServerEntries(end.Audit); err != nil {
		return backup.RestoreRecord{}, err
	}

	var out backup.RestoreRecord

	finish := func(q *db.Queries) error {
		var err error

		out, err = s.finishRestoreIn(ctx, q, f, end)

		return err
	}

	// Only an end with entries takes the lock of the server audit log.
	var err error
	if len(end.Audit) == 0 {
		err = s.inControlTx(ctx, finish)
	} else {
		err = runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
			if finishErr := finish(tx.q); finishErr != nil {
				return finishErr
			}

			_, appendErr := appendServerEntries(ctx, tx, end.Audit)

			return appendErr
		})
	}

	if err != nil {
		return backup.RestoreRecord{}, err
	}

	return out, nil
}

// finishRestoreIn ends the running restore of end under the fence f, records
// the step of f and returns the finished row.
func (s *Store) finishRestoreIn(
	ctx context.Context, q *db.Queries, f durable.StepFence, end backup.RestoreEnd,
) (backup.RestoreRecord, error) {
	if err := recordedRestore(ctx, q, f, end.ID); err != nil {
		return backup.RestoreRecord{}, err
	}

	if err := refuseSwappedEnd(ctx, q, f, end); err != nil {
		return backup.RestoreRecord{}, err
	}

	row, err := runningRestore(ctx, q, end.ID)
	if err != nil {
		return backup.RestoreRecord{}, err
	}

	if endErr := s.closeRestore(ctx, q, end, row); endErr != nil {
		return backup.RestoreRecord{}, endErr
	}

	got, err := q.GetRestore(ctx, end.ID.String())
	if err != nil {
		return backup.RestoreRecord{}, fmt.Errorf("select finished restore: %w", err)
	}

	return restoreRecord(got)
}

// refuseSwappedEnd refuses the end of a restore that says that the live data
// did not change, when the operation of f has a record of the swap. The caller
// checked f in the transaction of q, so it holds the lock of the operation row,
// and a swap that still commits ended before this read.
func refuseSwappedEnd(ctx context.Context, q *db.Queries, f durable.StepFence, end backup.RestoreEnd) error {
	if !end.LiveUnchanged {
		return nil
	}

	swapped, err := q.DurableStepExists(ctx, db.DurableStepExistsParams{
		OperationID: string(f.Operation), Name: backup.RestoreStepSwap,
	})
	if err != nil {
		return fmt.Errorf("read the swap record of restore %s: %w", end.ID, err)
	}

	if swapped {
		return backup.ErrRestoreLiveChanged
	}

	return nil
}

// closeRestore ends the running restore end.ID in the transaction of q. With
// end.LeaveMaintenance, and when row says that the restore holds the
// maintenance mode that it entered, it leaves maintenance mode first.
func (s *Store) closeRestore(
	ctx context.Context, q *db.Queries, end backup.RestoreEnd, row db.GetRestoreMaintenanceRow,
) error {
	// The lock of the state row orders this end and a leave by an operator. Each
	// of them takes it before it reads or changes a mark. It locks the row
	// without counting an entry of maintenance mode.
	if _, err := q.LockInstallationState(ctx); err != nil {
		return fmt.Errorf("lock the installation state for restore %s: %w", end.ID, maintenance.ErrUnavailable)
	}

	// The swap marked the row, and only checks that passed cleared the marks. So
	// a mark that is left says that the live data of this restore, or of an
	// earlier one, did not pass its checks.
	_, keep, err := uncheckedRow(ctx, q)
	if err != nil {
		return err
	}

	// Only the restore changes its flag, so the flag of this read is current.
	// The rest of the stay is read under the lock of the state.
	if row.MaintenanceEntered && end.LeaveMaintenance && !keep {
		if err := s.leaveAtRestoreEnd(ctx, q, end.ID); err != nil {
			return err
		}
	}

	return endRestore(ctx, q, end)
}

// uncheckedKeeper is a restore whose live data did not pass its checks.
type uncheckedKeeper struct {
	id backup.RestoreID
	// entered says that the restore entered the maintenance mode that it keeps.
	entered bool
	// running says that the restore did not end: its checks can still pass.
	running bool
}

// refusal is the error of a leave that the restore k refuses.
func (k uncheckedKeeper) refusal() error {
	return &maintenance.UncheckedRestoreError{Restore: k.id.String(), Running: k.running}
}

// uncheckedRow reads the restore whose live data did not pass its checks: a
// running restore after its swap, or else the newest ended one. It reports
// false when there is none.
func uncheckedRow(ctx context.Context, q *db.Queries) (uncheckedKeeper, bool, error) {
	none := uncheckedKeeper{id: "", entered: false, running: false}

	stored, err := q.GetUncheckedRestore(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select the restore with unchecked data: %w", maintenance.ErrUnavailable)
	}

	// The ID is data of the database, and it reaches answers and the audit log.
	// A row with another shape is not one that this server wrote.
	id, err := backup.ParseRestoreID(stored.ID)
	if err != nil {
		return none, false, fmt.Errorf("select the restore with unchecked data: %w", backup.ErrCorrupt)
	}

	return uncheckedKeeper{
		id: id, entered: stored.MaintenanceEntered,
		running: stored.State == string(backup.RestoreChecking) || stored.State == string(backup.RestoreApplying),
	}, true, nil
}

// leaveAtRestoreEnd moves the installation from maintenance to normal
// operation at the end of restore id, in the transaction of q, when the
// restore can end the mode. It does nothing when the mode ended, or when
// another caller entered it after the restore. While a change of the audit
// chain waits, the restore ends and maintenance mode stays. The log then says
// why, and what ends the mode.
func (s *Store) leaveAtRestoreEnd(ctx context.Context, q *db.Queries, id backup.RestoreID) error {
	waitErr := checkNoChainWait(ctx, q)
	held := errors.Is(waitErr, maintenance.ErrHeld)

	if waitErr != nil && !held {
		return fmt.Errorf("leave maintenance mode at the end of restore %s: %w", id, waitErr)
	}

	// The check of the wait locked the state. An earlier read can be older than
	// a leave and a new entry of an operator, so the row is read under the lock.
	row, err := runningRestore(ctx, q, id)
	if err != nil {
		return err
	}

	if !endsMaintenance(row) {
		s.logger.InfoContext(ctx, "The restore does not end maintenance mode, because the mode ended during the "+
			"restore or because another caller entered it too. If the mode is on, an administrator must leave it",
			slog.String("restore_id", id.String()))

		return nil
	}

	if held {
		s.logger.WarnContext(ctx, "The installation stays in maintenance mode after the restore, because a change of "+
			"the audit chain waits. When that change ends, an administrator must leave maintenance mode",
			slog.String("restore_id", id.String()))

		return nil
	}

	params := db.SetInstallationStateIfParams{
		Next: string(maintenance.StateNormal), Expected: string(maintenance.StateMaintenance),
	}
	if _, err := q.SetInstallationStateIf(ctx, params); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf(
			"leave maintenance mode at the end of restore %s: %w",
			id,
			storeerr.Sentinel(maintenance.ErrUnavailable, translate(err)),
		)
	}

	return nil
}

// endRestore ends the running restore end.ID in the transaction of q.
func endRestore(ctx context.Context, q *db.Queries, end backup.RestoreEnd) error {
	current, err := q.GetRestore(ctx, end.ID.String())
	if err != nil {
		return fmt.Errorf("select restore: %w", err)
	}

	if current.DataUnchecked {
		if end, err = end.Unchecked(); err != nil {
			return err
		}
	}

	report := current.DevReport

	if end.DevReport != nil {
		if report, err = codec.EncodeDevReport(*end.DevReport); err != nil {
			return err
		}
	}

	n, err := q.EndRestore(ctx, db.EndRestoreParams{
		State:     string(end.State),
		Error:     end.Error,
		EndedAtMs: backupEndedAt(end.EndedAt),
		DevReport: report,
		ID:        end.ID.String(),
	})
	if err != nil {
		return fmt.Errorf("finish restore: %w", err)
	}

	if n == 0 {
		return backup.ErrRestoreNotRunning
	}

	return nil
}

// FailEndedRestores implements backup.RestoreOperations.
func (s *Store) FailEndedRestores(
	ctx context.Context, endedAt time.Time, leave bool, ids []backup.RestoreID,
) ([]backup.RestoreRecord, error) {
	rows, err := s.ListRestores(ctx)
	if err != nil {
		return nil, err
	}

	var failed []backup.RestoreRecord

	for i := range rows {
		if !slices.Contains(ids, rows[i].ID) ||
			(rows[i].State != backup.RestoreChecking && rows[i].State != backup.RestoreApplying) {
			continue
		}

		record, ended, err := s.failEndedRestore(ctx, backup.RestoreEnd{
			ID: rows[i].ID, State: backup.RestoreFailed, Error: "", EndedAt: endedAt, DevReport: nil,
			LeaveMaintenance: leave, LiveUnchanged: false, Audit: nil,
		})
		if err != nil {
			return failed, err
		}

		if ended {
			failed = append(failed, record)
		}
	}

	return failed, nil
}

// restoreOperationEnded reports whether an operation in state ended canceled or
// failed.
func restoreOperationEnded(state string) (bool, error) {
	switch durable.State(state) {
	case durable.StateCanceled, durable.StateFailed:
		return true, nil
	case durable.StatePending, durable.StateRunning, durable.StateSucceeded:
		return false, nil
	default:
		return false, fmt.Errorf("%w: state %q", errUnknownDurableState, state)
	}
}

// failEndedRestore marks the running restore end.ID failed when its operation
// ended canceled or failed, in one transaction. It reports whether it did.
func (s *Store) failEndedRestore(
	ctx context.Context, end backup.RestoreEnd,
) (backup.RestoreRecord, bool, error) {
	var (
		out   backup.RestoreRecord
		ended bool
	)

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		var failErr error

		out, ended, failErr = s.failEndedRestoreIn(ctx, q, end)

		return failErr
	})

	return out, ended, err
}

// failEndedRestoreIn is failEndedRestore in the transaction of q, for the
// end of the restore end.ID with the text and the report that its operation
// gives.
func (s *Store) failEndedRestoreIn(
	ctx context.Context, q *db.Queries, end backup.RestoreEnd,
) (backup.RestoreRecord, bool, error) {
	var none backup.RestoreRecord

	id := end.ID

	op, err := q.GetDurableOperationByKey(ctx, backup.RestoreOperationKey(id))
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select the operation of restore %s: %w", id, err)
	}

	ended, err := restoreOperationEnded(op.State)
	if err != nil || !ended {
		return none, false, err
	}

	row, err := runningRestore(ctx, q, id)
	if errors.Is(err, backup.ErrRestoreNotRunning) || errors.Is(err, backup.ErrRestoreNotFound) {
		return none, false, nil
	}

	if err != nil {
		return none, false, err
	}

	stopped, err := withSteps(ctx, q, op)
	if err != nil {
		return none, false, err
	}

	end.Error, end.DevReport = backup.StoppedRestoreEnd(stopped)

	if endErr := s.closeRestore(ctx, q, end, row); endErr != nil {
		return none, false, endErr
	}

	got, err := q.GetRestore(ctx, id.String())
	if err != nil {
		return none, false, fmt.Errorf("select failed restore: %w", err)
	}

	out, err := restoreRecord(got)
	if err != nil {
		return none, false, err
	}

	return out, true, nil
}

// StageRestore implements backup.RestoreStaging.
func (s *Store) StageRestore(
	ctx context.Context, a backup.StagingArea, in backup.RestoreStageInput,
) (backup.Summary, backup.DevStripReport, error) {
	var none backup.DevStripReport

	schema, err := areaSchema(a)
	if err != nil {
		return backup.Summary{}, none, err
	}

	stage, err := s.portableStage(ctx, in.Open, in.Want, in.Files, in.Options)
	if err != nil {
		return backup.Summary{}, none, err
	}

	// The areas of the earlier tokens of this restore, and a itself, go
	// first. An area of a higher token belongs to a newer holder.
	earlier := func(b backup.StagingArea) bool { return b.Restore == a.Restore && b.Token <= a.Token }
	if dropErr := s.dropAreas(ctx, earlier); dropErr != nil {
		return backup.Summary{}, none, dropErr
	}

	stage.staging = schema

	sum, err := s.buildChecked(ctx, stage)
	if err != nil {
		return backup.Summary{}, none, err
	}

	if !in.Strip {
		return sum, none, nil
	}

	report, err := s.stripSchema(ctx, schema, in.StripMode)
	if err != nil {
		return backup.Summary{}, none, errors.Join(err, s.dropStagingSchema(context.WithoutCancel(ctx), schema))
	}

	return sum, report, nil
}

// dropAreas drops each staging area of this database that keep selects.
func (s *Store) dropAreas(ctx context.Context, drop func(backup.StagingArea) bool) error {
	areas, err := s.ListRestoreAreas(ctx)
	if err != nil {
		return err
	}

	for _, b := range areas {
		if !drop(b) {
			continue
		}

		schema, schemaErr := areaSchema(b)
		if schemaErr != nil {
			return schemaErr
		}

		if dropErr := s.dropStagingSchema(ctx, schema); dropErr != nil {
			return dropErr
		}
	}

	return nil
}

// ApplyRestoreArea implements backup.RestoreStaging.
func (s *Store) ApplyRestoreArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	// Defense in depth: the service and the decoder of the swap record check
	// the decision too; this check stays so that no caller of the store
	// replaces the access tables without the live row of each kept setting.
	if err := backup.ValidateSwapDecision(d); err != nil {
		return backup.KeepAccessResult{}, err
	}

	schema, err := areaSchema(a)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	previous, err := previousSchemaOf(a.Restore)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	exists, err := s.schemaExists(ctx, schema)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	// staged is the error of a swap whose staged schema does not exist. The
	// swap reports it after the checks of the fence and of the state.
	var staged error
	if !exists {
		staged = fmt.Errorf("apply staging area %s: %w", a, backup.ErrCorrupt)
	}

	plan := swapPlan{
		restore: a.Restore,
		staging: schema, previous: previous, keepAccess: d.KeepAccessTables, keepSettings: d.KeepSettingKeys,
		before: func(tx pgx.Tx) error {
			if startErr := s.checkSwapStart(ctx, s.queries.WithTx(tx), f, a, staged); startErr != nil {
				return startErr
			}

			return checkWidenedSetting(ctx, tx, d)
		},
		after: func(tx pgx.Tx, kept backup.KeepAccessResult) error {
			// The fence comes after the copy of the durable control tables,
			// under the lock of that copy, so the restored schema holds the
			// last committed row of the operation. The check locks that row,
			// so a cancel before the swap and the swap have one winner: a
			// cancel that committed before the copy fails the check, and a
			// cancel after it waits for the commit and finds the step
			// recorded. The swap takes the row only here, at its end, so a
			// renewal of the claim does not wait for the checks and the
			// renames. It waits from the lock of the copy to the commit.
			q := s.queries.WithTx(tx)

			row, now, fenceErr := fencedRestore(ctx, q, f, a.Restore)
			if fenceErr != nil {
				return fenceErr
			}

			// The swap has put the restored schema in place, so q reads the
			// rows that the commit makes live.
			if pathErr := checkRestoredSignInPath(ctx, q, d); pathErr != nil {
				return pathErr
			}

			recorded, recordErr := withSwappedSetting(ctx, tx, d)
			if recordErr != nil {
				return recordErr
			}

			return recordSwap(ctx, q, restoreSwapRecord{
				at: stepAt{row: row, now: now}, fence: f, restore: a.Restore,
				result: backup.EncodeRestoreSwap(kept, recorded),
			})
		},
	}

	kept, err := s.swapStaging(ctx, plan)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	return kept, nil
}

// checkWidenedSetting refuses a swap that widens when the live row of the
// restore access setting does not say true. The read locks the row with FOR
// SHARE, in the swap transaction and before the schema swap, so no write
// changes the row before the commit. The swap step makes the failure
// permanent (the error is ErrCorrupt).
//
// The store reads only the database row. Today no static source maps this
// key, so the effective value of the service and the row of the store cannot
// differ. If a static source is added, this check must read the effective
// value too.
//
// Defense in depth: the service checks the setting too. This check stays so
// that a bug in swapDecision or widenedAccess, or a new caller of the store,
// cannot replace the access tables while the setting is off. It does not rely
// on the service, on the route or on the decoder of the swap record.
func checkWidenedSetting(ctx context.Context, tx pgx.Tx, d backup.SwapDecision) error {
	if !d.Widened {
		return nil
	}

	var value string

	err := statementOf(
		`SELECT value FROM settings WHERE scope_id = $1 AND key = $2 FOR SHARE`,
	).queryRow(ctx, tx, serverScopeID, backup.SettingRestoreAccessTables).
		Scan(&value)

	switch {
	case err == nil && backup.EffectiveRestoreAccessSettingText(value) == "true":
		return nil
	case err == nil || errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf(
			"widen the swap while %s is not true: %w",
			backup.SettingRestoreAccessTables,
			backup.ErrCorrupt,
		)
	default:
		return fmt.Errorf("read live setting row: %w", backup.ErrExportRead)
	}
}

// checkSwapStart runs the checks at the start of the swap of area a with the
// fence f, in the transaction of q, before the first change: the fence, the
// installation state, that maintenance mode did not end since the restore
// recorded its stay, and then staged, the error of a staged schema that does
// not exist, or nil.
func (s *Store) checkSwapStart(
	ctx context.Context, q *db.Queries, f durable.StepFence, a backup.StagingArea, staged error,
) error {
	// The first check of the fence reads the row of the operation with no
	// lock, so that a stale holder fails before any change, with the error
	// of the fence. It takes no lock: a renewal of the claim must not wait
	// for the rest of the swap. The check that counts is the one under the
	// lock, at the end of the swap.
	if err := peekStep(ctx, q, f); err != nil {
		return err
	}

	if err := ownsRestore(ctx, q, f, a.Restore); err != nil {
		return err
	}

	// The swap runs only in maintenance mode, so no tool traffic writes
	// during it. The lock holds the state until the commit.
	state, err := q.LockInstallationState(ctx)
	if err != nil {
		return fmt.Errorf(
			"read installation state postgres database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, translate(err)),
		)
	}

	if maintenance.State(state) != maintenance.StateMaintenance {
		return fmt.Errorf("swap restore area %s in state %q: %w", a, state, maintenance.ErrStateChanged)
	}

	// The read comes after the lock, so no leave can commit between them.
	row, err := runningRestore(ctx, q, a.Restore)
	if err != nil {
		return err
	}

	if !row.SameStay {
		return fmt.Errorf("swap restore area %s: maintenance mode ended since the restore found it on: %w", a,
			maintenance.ErrStateChanged)
	}

	return staged
}

// schemaExists reports whether the schema name exists in this database.
func (s *Store) schemaExists(ctx context.Context, name string) (bool, error) {
	var n int

	stmt := statementOf("SELECT count(*) FROM pg_namespace WHERE nspname = $1")

	if err := stmt.queryRow(ctx, s.reads, name).Scan(&n); err != nil {
		return false, fmt.Errorf("read schema %q: %w", name, err)
	}

	return n > 0, nil
}

// CleanRestoreAreas implements backup.RestoreStaging.
func (s *Store) CleanRestoreAreas(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, lockWait time.Duration,
) ([]backup.StagingArea, error) {
	if _, err := backup.ParseRestoreID(id.String()); err != nil {
		return nil, fmt.Errorf("clean restore areas: %w", err)
	}

	areas, err := s.ListRestoreAreas(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := s.ListRestores(ctx)
	if err != nil {
		return nil, err
	}

	previousNames, err := s.schemasWithPrefix(ctx, previousPrefix)
	if err != nil {
		return nil, err
	}

	drop, previous := cleanPlan(id, areas, rows, previousNames)

	names, err := cleanSchemas(drop, previous)
	if err != nil {
		return nil, err
	}

	err = s.inLongTx(ctx, backupBound(), readWriteOpts(), func(tx pgx.Tx) error {
		// The fence comes before the first drop, and the record of the step
		// commits with the drops.
		if fenceErr := recordedRestore(ctx, s.queries.WithTx(tx), f, id); fenceErr != nil {
			return fenceErr
		}

		return dropCleanSchemas(ctx, tx, names, lockWait)
	})
	if err != nil {
		return nil, err
	}

	return drop, nil
}

// cleanSchemas returns the schemas of the areas drop, with their control
// schemas, and the previous schemas.
func cleanSchemas(drop []backup.StagingArea, previous []string) ([]string, error) {
	names := make([]string, 0, 2*len(drop)+len(previous))

	for _, a := range drop {
		schema, err := areaSchema(a)
		if err != nil {
			return nil, err
		}

		names = append(names, schema, schema+"_control")
	}

	return append(names, previous...), nil
}

// dropCleanSchemas drops the schemas names in tx. Each drop waits for its
// locks for lockWait at most, and a drop that waits longer is ErrRestoreBusy.
func dropCleanSchemas(ctx context.Context, tx pgx.Tx, names []string, lockWait time.Duration) error {
	wait := strconv.FormatInt(max(lockWait, time.Millisecond).Milliseconds(), 10) + "ms"
	if _, err := statementOf("SELECT set_config('lock_timeout', $1, true)").exec(ctx, tx, wait); err != nil {
		return fmt.Errorf("set the lock timeout of the cleanup: %w", err)
	}

	for _, name := range names {
		// Defense in depth: every name comes from areaSchema or
		// previousSchemaOf; this check stays so that a defect there never
		// drops a live schema. The quoting of pgIdent does not rely on it.
		if !cleanSchemaPattern.MatchString(name) {
			return fmt.Errorf("drop schema %q: %w", name, backup.ErrCorrupt)
		}

		if _, err := statementOf("DROP SCHEMA IF EXISTS "+pgIdent(name)+" CASCADE").exec(ctx, tx); err != nil {
			if isLockTimeout(err) {
				return fmt.Errorf("drop schema %q: %w", name, backup.ErrRestoreBusy)
			}

			return fmt.Errorf("drop schema %q: %w", name, err)
		}
	}

	return nil
}

// cleanPlan returns the staging areas and the previous schemas that the
// cleanup of restore id drops: each area and the previous schema of id, and
// those of each restore whose row in rows ended. An area or a previous schema
// of a restore with no row stays: another installation can share the
// database. existing names the previous schemas of the database.
func cleanPlan(
	id backup.RestoreID, areas []backup.StagingArea, rows []backup.RestoreRecord, existing []string,
) ([]backup.StagingArea, []string) {
	ended := map[backup.RestoreID]bool{id: true}

	for i := range rows {
		if rows[i].State == backup.RestoreSucceeded || rows[i].State == backup.RestoreFailed {
			ended[rows[i].ID] = true
		}
	}

	drop := make([]backup.StagingArea, 0, len(areas))

	for _, a := range areas {
		if ended[a.Restore] {
			drop = append(drop, a)
		}
	}

	previous := make([]string, 0, len(existing))

	for restore := range ended {
		if name, err := previousSchemaOf(restore); err == nil && slices.Contains(existing, name) {
			previous = append(previous, name)
		}
	}

	slices.Sort(previous)

	return drop, previous
}

// schemasWithPrefix returns the names of the schemas of this database that
// start with prefix, in order.
func (s *Store) schemasWithPrefix(ctx context.Context, prefix string) ([]string, error) {
	rows, err := statementOf(
		"SELECT nspname FROM pg_namespace WHERE starts_with(nspname, $1) ORDER BY nspname",
	).query(ctx, s.reads, prefix)
	if err != nil {
		return nil, fmt.Errorf("list schemas: %w", err)
	}

	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list schemas: %w", err)
	}

	return names, nil
}

// ListRestoreAreas implements backup.RestoreStaging.
func (s *Store) ListRestoreAreas(ctx context.Context) ([]backup.StagingArea, error) {
	names, err := s.schemasWithPrefix(ctx, areaPrefix)
	if err != nil {
		return nil, err
	}

	var out []backup.StagingArea

	for _, name := range names {
		if a, ok := parseAreaSchema(name); ok {
			out = append(out, a)
		}
	}

	slices.SortFunc(out, func(x, y backup.StagingArea) int {
		if c := strings.Compare(x.Restore.String(), y.Restore.String()); c != 0 {
			return c
		}

		return int(x.Token - y.Token)
	})

	return out, nil
}
