package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// areaInfix joins the name of the live database file and the name of a
// staging area: the area of restore rst-<id> and token <token> is the file
// <database>.stage-rst-<id>-<token> next to the live database.
const areaInfix = ".stage-"

// areaSuffixPattern matches the part of a staging file name after the name
// of the live database file and areaInfix.
var areaSuffixPattern = regexp.MustCompile(`^(rst-[a-z2-7]{20})-([1-9]\d{0,18})$`)

// areaPath returns the path of the staging file of the area a. It checks a
// again, so a value that the service did not build never reaches a path.
func (s *Store) areaPath(a backup.StagingArea) (string, error) {
	// Defense in depth: the service builds each area with NewStagingArea;
	// this check stays so that no caller of the port can put another value
	// into a path. The containment check below does not rely on it.
	checked, err := backup.NewStagingArea(a.Restore, a.Token)
	if err != nil {
		return "", err
	}

	dir := filepath.Dir(s.path)
	name := filepath.Base(s.path) + areaInfix + checked.Restore.String() + "-" + strconv.FormatInt(checked.Token, 10)
	path := filepath.Join(dir, name)

	// Defense in depth: the name holds no separator, so the path stays in
	// the directory of the live database. This check stays so that a change
	// of the name rule cannot leave that directory.
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel != name || strings.ContainsRune(rel, filepath.Separator) {
		return "", fmt.Errorf("staging area %s: %w", a, backup.ErrInvalidRestoreID)
	}

	return path, nil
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
		return db.DurableOperation{}, 0, err
	}

	// Defense in depth: the fence checked above is live, but it must belong
	// to the operation of this restore. The service passes the right fence;
	// this check stays so that no caller can write the row of one restore
	// under the claim of another operation.
	if ownErr := ownsRestore(ctx, q, f, id); ownErr != nil {
		return db.DurableOperation{}, 0, ownErr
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
	if errors.Is(err, sql.ErrNoRows) {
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inControlTx(ctx, func(q *db.Queries) error {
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

	_, created, err := startDurable(ctx, q, start)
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

	s.mu.RLock()
	defer s.mu.RUnlock()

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
	s.mu.RLock()
	defer s.mu.RUnlock()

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
			MaintenanceEntered: 1, MaintenanceEntry: row.MaintenanceEntries + 1,
			MaintenanceLeaves: row.MaintenanceLeaves, ID: id.String(),
		})
	})

	return err
}

// LeaveRestoreMaintenance implements backup.RestoreOperations.
func (s *Store) LeaveRestoreMaintenance(ctx context.Context, f durable.StepFence, id backup.RestoreID) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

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
	return row.MaintenanceEntered != 0 && row.SameStay != 0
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
		MaintenanceEntered: 0, MaintenanceEntry: row.MaintenanceEntry,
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
	s.mu.RLock()
	defer s.mu.RUnlock()

	var entered bool

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		row, now, err := fencedRestore(ctx, q, f, id)
		if err != nil {
			return err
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

	flag := int64(0)
	if entered {
		flag = 1
	}

	// The row holds the state and the count of the leaves of one snapshot.
	// The swap compares the count, so a leave after this read stops it.
	stay := db.SetRestoreMaintenanceEnteredParams{
		MaintenanceEntered: flag, MaintenanceEntry: restore.MaintenanceEntry,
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
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inControlTx(ctx, func(q *db.Queries) error {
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inControlTx(ctx, func(q *db.Queries) error {
		if _, _, err := fencedRestore(ctx, q, f, id); err != nil {
			return err
		}

		row, err := q.GetRestoreAuditEvents(ctx, id.String())
		if errors.Is(err, sql.ErrNoRows) {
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	var earlier int

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		var (
			changed  bool
			countErr error
		)

		earlier, changed, countErr = countSwapTry(ctx, q, f, id)
		if countErr != nil || !changed {
			return countErr
		}

		return appendSwapTryEntries(ctx, q, earlier, entries)
	})
	if err != nil {
		return 0, err
	}

	return earlier, nil
}

// appendSwapTryEntries appends entries[0] when earlier is 1 and entries[1]
// when earlier is MaxSwapRollbacks, in the transaction of q.
func appendSwapTryEntries(ctx context.Context, q *db.Queries, earlier int, entries []audit.Entry) error {
	if earlier == 1 {
		if _, err := appendAuditEntry(ctx, q, entries[0]); err != nil {
			return err
		}
	}

	if earlier == backup.MaxSwapRollbacks {
		if _, err := appendAuditEntry(ctx, q, entries[1]); err != nil {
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
	if errors.Is(err, sql.ErrNoRows) {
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
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, backup.ErrRestoreNotRunning
	}

	if err != nil {
		return 0, false, fmt.Errorf("count the swap try of restore %s: %w", id, err)
	}

	return int(next) - 1, true, nil
}

// CheckRestoreFence implements backup.RestoreOperations.
func (s *Store) CheckRestoreFence(ctx context.Context, f durable.StepFence, id backup.RestoreID) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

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
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetRestoreAuditEvents(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, backup.ErrRestoreNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("select restore audit events: %w", err)
	}

	return backup.DecodeRestoreEvents(row.AuditEvents)
}

// RestoreMaintenanceEntered implements backup.RestoreOperations.
func (s *Store) RestoreMaintenanceEntered(ctx context.Context, id backup.RestoreID) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetRestoreMaintenance(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return false, backup.ErrRestoreNotFound
	}

	if err != nil {
		return false, fmt.Errorf("select restore: %w", err)
	}

	return row.MaintenanceEntered != 0, nil
}

// HoldsRestoreMaintenance implements backup.RestoreOperations.
func (s *Store) HoldsRestoreMaintenance(ctx context.Context, id backup.RestoreID) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetRestoreMaintenance(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return false, backup.ErrRestoreNotFound
	}

	if err != nil {
		return false, fmt.Errorf("select restore: %w", err)
	}

	return holdsMaintenance(row), nil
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	var count int

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		var (
			changed  bool
			deferErr error
		)

		count, changed, deferErr = countCleanupWait(ctx, q, f, id, wait)
		if deferErr != nil || !changed {
			return deferErr
		}

		return appendCleanupEntries(ctx, q, count, entries)
	})
	if err != nil {
		return 0, err
	}

	return count, nil
}

// appendCleanupEntries appends entries[0] when count is 1 and entries[1]
// when count is MaxCleanupDeferrals, in the transaction of q.
func appendCleanupEntries(ctx context.Context, q *db.Queries, count int, entries []audit.Entry) error {
	if count == 1 {
		if _, err := appendAuditEntry(ctx, q, entries[0]); err != nil {
			return err
		}
	}

	if count == backup.MaxCleanupDeferrals {
		if _, err := appendAuditEntry(ctx, q, entries[1]); err != nil {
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
	if errors.Is(err, sql.ErrNoRows) {
		return 0, backup.ErrRestoreNotRunning
	}

	if err != nil {
		return 0, fmt.Errorf("count the cleanup wait of restore %s: %w", id, err)
	}

	return int(next), nil
}

// UncheckedRestore implements backup.RestoreOperations.
func (s *Store) UncheckedRestore(ctx context.Context) (backup.RestoreID, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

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

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inControlTx(ctx, func(q *db.Queries) error {
		if err := leaveUnchecked(ctx, q, id); err != nil {
			return err
		}

		_, err := appendAuditEntry(ctx, q, entry)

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
	if errors.Is(err, sql.ErrNoRows) {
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	var stored []audit.Entry

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		var appendErr error

		stored, appendErr = appendRestoreEntries(ctx, q, f, id, entries)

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

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inControlTx(ctx, func(q *db.Queries) error {
		if _, err := appendRestoreEntries(ctx, q, f, id, entries); err != nil {
			return err
		}

		return clearUnchecked(ctx, q)
	})
}

// PassRestoreChecksUnaudited implements backup.RestoreOperations.
func (s *Store) PassRestoreChecksUnaudited(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, result []byte,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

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
// and records the step of f, in the transaction of q.
func appendRestoreEntries(
	ctx context.Context, q *db.Queries, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) ([]audit.Entry, error) {
	result := backup.RestoreAuditResult(entries)
	if err := recordedRestoreWith(ctx, q, f, id, result); err != nil {
		return nil, err
	}

	if err := applyingRestore(ctx, q, id); err != nil {
		return nil, err
	}

	return appendEntries(ctx, q, entries)
}

// appendEntries appends entries, in order, in the transaction of q.
func appendEntries(ctx context.Context, q *db.Queries, entries []audit.Entry) ([]audit.Entry, error) {
	stored := make([]audit.Entry, 0, len(entries))

	for i := range entries {
		got, appendErr := appendAuditEntry(ctx, q, entries[i])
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	var out backup.RestoreRecord

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		var finishErr error

		out, finishErr = s.finishRestoreIn(ctx, q, f, end)

		return finishErr
	})
	if err != nil {
		return backup.RestoreRecord{}, err
	}

	return out, nil
}

// finishRestoreIn records the step, checks for a late swap and writes the
// end and its audit entries in the same transaction.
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

	if _, appendErr := appendEntries(ctx, q, end.Audit); appendErr != nil {
		return backup.RestoreRecord{}, appendErr
	}

	got, err := q.GetRestore(ctx, end.ID.String())
	if err != nil {
		return backup.RestoreRecord{}, fmt.Errorf("select finished restore: %w", err)
	}

	return restoreFromRow(got)
}

// refuseSwappedEnd refuses the end of a restore that says that the live data
// did not change, when the operation of f has a record of the swap. The caller
// checked f in the transaction of q, so it is a write transaction, and no swap
// commits next to it.
func refuseSwappedEnd(ctx context.Context, q *db.Queries, f durable.StepFence, end backup.RestoreEnd) error {
	if !end.LiveUnchanged {
		return nil
	}

	swapped, err := q.CountDurableStep(ctx, db.CountDurableStepParams{
		OperationID: string(f.Operation), Name: backup.RestoreStepSwap,
	})
	if err != nil {
		return fmt.Errorf("read the swap record of restore %s: %w", end.ID, err)
	}

	if swapped > 0 {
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
	if row.MaintenanceEntered != 0 && end.LeaveMaintenance && !keep {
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
	if errors.Is(err, sql.ErrNoRows) {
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
		id: id, entered: stored.MaintenanceEntered != 0,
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
	if _, err := q.SetInstallationStateIf(ctx, params); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("leave maintenance mode at the end of restore %s: %w", id, maintenance.ErrUnavailable)
	}

	return nil
}

// endRestore ends the running restore end.ID in the transaction of q.
func endRestore(ctx context.Context, q *db.Queries, end backup.RestoreEnd) error {
	current, err := q.GetRestore(ctx, end.ID.String())
	if err != nil {
		return fmt.Errorf("select restore: %w", err)
	}

	if current.DataUnchecked != 0 {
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
		EndedAtMs: optionalMillis(end.EndedAt),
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
func restoreOperationEnded(id backup.RestoreID, state string) (bool, error) {
	switch durable.State(state) {
	case durable.StateCanceled, durable.StateFailed:
		return true, nil
	case durable.StatePending, durable.StateRunning, durable.StateSucceeded:
		return false, nil
	default:
		return false, fmt.Errorf("durable operation of restore %s has the unknown state %q: %w", id, state,
			errUnknownDurableState)
	}
}

// failEndedRestore marks the running restore end.ID failed when its operation
// ended canceled or failed, in one transaction. It reports whether it did.
func (s *Store) failEndedRestore(
	ctx context.Context, end backup.RestoreEnd,
) (backup.RestoreRecord, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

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
	if errors.Is(err, sql.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select the operation of restore %s: %w", id, err)
	}

	ended, err := restoreOperationEnded(id, op.State)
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

	stopped, err := loadDurable(ctx, q, op)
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

	out, err := restoreFromRow(got)
	if err != nil {
		return none, false, err
	}

	return out, true, nil
}

// StageRestore implements backup.RestoreStaging.
func (s *Store) StageRestore(
	ctx context.Context, a backup.StagingArea, in backup.RestoreStageInput,
) (backup.Summary, backup.DevStripReport, error) {
	var (
		sum    backup.Summary
		report backup.DevStripReport
	)

	err := s.files.run(ctx, func(ctx context.Context) error {
		var err error

		sum, report, err = s.stageArea(ctx, a, in)

		return err
	})

	return sum, report, err
}

// stageArea is StageRestore inside the count of the calls that change files.
func (s *Store) stageArea(
	ctx context.Context, a backup.StagingArea, in backup.RestoreStageInput,
) (backup.Summary, backup.DevStripReport, error) {
	var none backup.DevStripReport

	path, err := s.areaPath(a)
	if err != nil {
		return backup.Summary{}, none, err
	}

	check, err := s.portableStage(ctx, in.Want, in.Files, in.Options)
	if err != nil {
		return backup.Summary{}, none, err
	}

	// The areas of the earlier tokens of this restore, and a itself, go
	// first. An area of a higher token belongs to a newer holder.
	earlier := func(b backup.StagingArea) bool { return b.Restore == a.Restore && b.Token <= a.Token }
	if removeErr := s.removeAreas(earlier); removeErr != nil {
		return backup.Summary{}, none, removeErr
	}

	sum, err := s.buildCheckedStaging(ctx, path, in.Open, check)
	if err != nil {
		return backup.Summary{}, none, err
	}

	if !in.Strip {
		return sum, none, nil
	}

	report, err := stripStagedFile(ctx, path, in.StripMode)
	if err != nil {
		return backup.Summary{}, none, errors.Join(backup.ErrDevStripIncomplete, err, removeSnapshotErr(path))
	}

	return sum, report, nil
}

// removeAreas removes the file of each staging area of this database that
// drop selects.
func (s *Store) removeAreas(drop func(backup.StagingArea) bool) error {
	areas, err := s.listAreas()
	if err != nil {
		return err
	}

	for _, b := range areas {
		if !drop(b) {
			continue
		}

		path, err := s.areaPath(b)
		if err != nil {
			return err
		}

		if err := removeSnapshotErr(path); err != nil {
			return fmt.Errorf("remove staging area %s: %w", b, err)
		}
	}

	return nil
}

// ApplyRestoreArea implements backup.RestoreStaging. The rename of a file
// cannot share a transaction with SQL, so the swap checks f on the live
// database under the store write lock, and records the step in the staged
// file, in its fence transaction. The rename then makes the record live with
// the restored data, or neither.
func (s *Store) ApplyRestoreArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	// Defense in depth: the service and the decoder of the swap record check
	// the decision too; this check stays so that no caller of the store
	// replaces the access tables without the live row of each kept setting.
	if decisionErr := backup.ValidateSwapDecision(d); decisionErr != nil {
		return backup.KeepAccessResult{}, decisionErr
	}

	var kept backup.KeepAccessResult

	err := s.files.run(ctx, func(ctx context.Context) error {
		var err error

		kept, err = s.applyArea(ctx, f, a, d)

		return err
	})

	return kept, err
}

// applyArea is ApplyRestoreArea after the check of d.
func (s *Store) applyArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	path, err := s.areaPath(a)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	var (
		row db.DurableOperation
		now int64
	)

	plan := swapPlan{
		restore: a.Restore,
		staged:  path, keepAccess: d.KeepAccessTables, keepSettings: d.KeepSettingKeys,
		prepare: func(ctx context.Context, work string) error {
			return s.prepareWorkCopy(ctx, f, a, path, work)
		},
		before: func(ctx context.Context) error {
			// The fence comes first, before the first change, so a cancel
			// before the swap and the swap have one winner.
			txErr := s.runTx(ctx, func(q *db.Queries) error {
				var fenceErr error

				row, now, fenceErr = fencedRestore(ctx, q, f, a.Restore)
				if fenceErr != nil {
					return fenceErr
				}

				return checkSwapState(ctx, q, a, path)
			}, nil)
			if txErr != nil {
				return txErr
			}

			return s.checkWidenedSetting(ctx, d)
		},
		after: func(ctx context.Context, tx *sql.Tx, kept backup.KeepAccessResult) error {
			// The rows of the staged file are the rows that the rename puts
			// live, with the kept access tables and settings already copied.
			if pathErr := checkRestoredSignInPath(ctx, db.New(tx), d); pathErr != nil {
				return pathErr
			}

			recorded, recordErr := withStagedSetting(ctx, tx, d)
			if recordErr != nil {
				return recordErr
			}

			return recordSwap(ctx, db.New(tx), restoreSwapRecord{
				at: stepAt{row: row, now: now}, fence: f, restore: a.Restore,
				result: backup.EncodeRestoreSwap(kept, recorded),
			})
		},
	}

	// The work copy, the first pass and the swap run one after the other, so
	// that a holder that lost its claim cannot write the work copy while
	// another holder swaps it.
	s.areaSwapMu.Lock()
	defer s.areaSwapMu.Unlock()

	if startErr := s.prepareSwap(ctx, f, a, path); startErr != nil {
		return backup.KeepAccessResult{}, startErr
	}

	kept, err := s.swapStaged(ctx, plan)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	return kept, nil
}

// prepareSwap makes the checks before the restore copies the staged file at
// path of the area a: it checks the files of the live database, and then f and
// the state of the swap.
//
// Each try of the swap makes these checks again.
//
// Defense in depth: the first pass and the swap check the fence and the state
// again. This check stays so that a stale holder does not copy the staged file,
// and it does not rely on the later checks. The private VFS checks the live
// database file and its -wal file again when the first pass and the swap attach
// the live database, because the copy of the staged file is between the two.
func (s *Store) prepareSwap(ctx context.Context, f durable.StepFence, a backup.StagingArea, path string) error {
	if err := s.checkLiveFiles(ctx); err != nil {
		return err
	}

	return s.checkSwapStart(ctx, f, a, path)
}

// prepareWorkCopy runs the first pass into the work copy at work of the area a,
// staged at path, before the store write lock.
func (s *Store) prepareWorkCopy(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, path, work string,
) error {
	if err := s.copyDurableFirstPass(ctx, f, a, path, work); err != nil {
		return err
	}

	if s.swapBeforeLockHook != nil {
		s.swapBeforeLockHook(ctx)
	}

	return nil
}

// checkSwapStart checks f and the state of the swap of the area a, staged at
// path, on the live database.
func (s *Store) checkSwapStart(ctx context.Context, f durable.StepFence, a backup.StagingArea, path string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.checkSwapStartLocked(ctx, f, a, path)
}

// checkSwapStartLocked is checkSwapStart for a caller that holds the lock of
// the store.
func (s *Store) checkSwapStartLocked(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, path string,
) error {
	return s.runTx(ctx, func(q *db.Queries) error {
		if _, _, fenceErr := fencedRestore(ctx, q, f, a.Restore); fenceErr != nil {
			return fenceErr
		}

		return checkSwapState(ctx, q, a, path)
	}, nil)
}

// copyDurableFirstPass copies the durable operations and steps of the live
// database into the work copy at work of the area a, staged at path, before
// the store write lock: the first pass of the copy of the control tables. A
// renewal of the claim of the restore does not wait for it. The swap copies the
// changes of the rows after this pass under the lock. It checks f and the state
// of the swap first, so a holder that lost its claim during the copy of the
// staged file writes nothing.
//
// Defense in depth: the swap checks f again under the store write lock, and
// its second pass makes the rows equal to the live rows whatever rows this
// pass left. This check stays so that a stale holder does not write the
// work copy, and it does not rely on the check of the swap or on the check
// before the copy.
func (s *Store) copyDurableFirstPass(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, path, work string,
) (err error) {
	// The pass reads the live database, also through its path, so Close waits
	// for it. The caller takes the lock again for the swap after this pass, so
	// the lock must not stay held.
	s.mu.RLock()
	defer s.mu.RUnlock()

	if startErr := s.checkSwapStartLocked(ctx, f, a, path); startErr != nil {
		return startErr
	}

	conn, err := openStagedFirstPass(work, s.widePolicy())
	if err != nil {
		return err
	}

	// The connection has the live database attached.
	defer func() { err = errors.Join(err, s.closer.close(conn)) }()

	if attachErr := attachLiveDatabase(ctx, conn, s.path); attachErr != nil {
		return attachErr
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("copy durable operations into the staging area %s: %w", a, err)
	}

	for _, stmt := range durableBulkCopy() {
		if _, execErr := statementOf(stmt).exec(ctx, tx); execErr != nil {
			return errors.Join(fmt.Errorf("copy durable operations into the staging area %s: %w", a, execErr),
				tx.Rollback())
		}
	}

	if s.swapInFirstPassHook != nil {
		s.swapInFirstPassHook(ctx)
	}

	if commitErr := tx.Commit(); commitErr != nil {
		return fmt.Errorf("copy durable operations into the staging area %s: %w", a, commitErr)
	}

	return nil
}

// checkWidenedSetting refuses a swap that widens when the live row of the
// restore access setting does not say true. A swap that does not widen needs
// no check. The swap step makes the failure permanent (the error is
// ErrCorrupt): a retry decides the same way.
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
func (s *Store) checkWidenedSetting(ctx context.Context, d backup.SwapDecision) error {
	if !d.Widened {
		return nil
	}

	var value string

	err := statementOf(
		`SELECT value FROM main.settings WHERE scope_id = ? AND key = ?`,
	).queryRow(ctx, s.conn, serverScopeID, backup.SettingRestoreAccessTables).
		Scan(&value)

	switch {
	case err == nil && backup.EffectiveRestoreAccessSettingText(value) == "true":
		return nil
	case err == nil || errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf(
			"widen the swap while %s is not true: %w",
			backup.SettingRestoreAccessTables,
			backup.ErrCorrupt,
		)
	default:
		return fmt.Errorf("read live setting row: %w", backup.ErrExportRead)
	}
}

// checkSwapState checks that the installation is in maintenance mode, that the
// mode did not end since the restore recorded its stay, and that the staged
// file at path exists. The swap runs only in maintenance mode, so
// no tool traffic writes during it. The store write lock holds the state until
// the rename.
func checkSwapState(ctx context.Context, q *db.Queries, a backup.StagingArea, path string) error {
	row, err := runningRestore(ctx, q, a.Restore)
	if err != nil {
		return err
	}

	if maintenance.State(row.InstallationState) != maintenance.StateMaintenance {
		return fmt.Errorf("swap restore area %s in state %q: %w", a, row.InstallationState, maintenance.ErrStateChanged)
	}

	if row.SameStay == 0 {
		return fmt.Errorf("swap restore area %s: maintenance mode ended since the restore found it on: %w", a,
			maintenance.ErrStateChanged)
	}

	if _, statErr := os.Stat(path); statErr != nil {
		return fmt.Errorf("apply staging area %s: %w", a, backup.ErrCorrupt)
	}

	return nil
}

// CleanRestoreAreas implements backup.RestoreStaging. SQLite keeps no old
// live data after the swap: the rename replaced the file. The removals of
// the files cannot share a transaction with SQL, so the cleanup checks f
// before the first removal and records the step after the last one.
func (s *Store) CleanRestoreAreas(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, _ time.Duration,
) ([]backup.StagingArea, error) {
	var dropped []backup.StagingArea

	err := s.files.run(ctx, func(ctx context.Context) error {
		var err error

		dropped, err = s.cleanAreas(ctx, f, id)

		return err
	})

	return dropped, err
}

// cleanAreas is CleanRestoreAreas inside the count of the calls that change files.
func (s *Store) cleanAreas(
	ctx context.Context, f durable.StepFence, id backup.RestoreID,
) ([]backup.StagingArea, error) {
	if _, err := backup.ParseRestoreID(id.String()); err != nil {
		return nil, fmt.Errorf("clean restore areas: %w", err)
	}

	err := func() error {
		s.mu.RLock()
		defer s.mu.RUnlock()

		return s.runTx(ctx, func(q *db.Queries) error {
			_, _, fenceErr := fencedRestore(ctx, q, f, id)

			return fenceErr
		}, nil)
	}()
	if err != nil {
		return nil, err
	}

	dropped, err := s.removeEndedAreas(ctx, id)
	if err != nil {
		return dropped, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	recordErr := s.inControlTx(ctx, func(q *db.Queries) error {
		return recordedRestore(ctx, q, f, id)
	})
	if recordErr != nil {
		return dropped, recordErr
	}

	return dropped, nil
}

// removeEndedAreas removes the file of each staging area of restore id and of
// each restore whose row ended. An area of a restore with no row here stays:
// another installation can share the directory. It returns the areas that it
// removed.
func (s *Store) removeEndedAreas(ctx context.Context, id backup.RestoreID) ([]backup.StagingArea, error) {
	rows, err := s.ListRestores(ctx)
	if err != nil {
		return nil, err
	}

	ended := map[backup.RestoreID]bool{id: true}

	for i := range rows {
		if rows[i].State == backup.RestoreSucceeded || rows[i].State == backup.RestoreFailed {
			ended[rows[i].ID] = true
		}
	}

	return s.removeAreasOf(ctx, ended)
}

// removeAreasOf removes the file of each staging area of a restore in ended,
// and returns the areas that it removed.
func (s *Store) removeAreasOf(ctx context.Context, ended map[backup.RestoreID]bool) ([]backup.StagingArea, error) {
	areas, err := s.listAreas()
	if err != nil {
		return nil, err
	}

	var dropped []backup.StagingArea

	for _, a := range areas {
		if !ended[a.Restore] {
			continue
		}

		// After Close, another store can stage an area of the same restore.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return dropped, fmt.Errorf("remove the staging areas: %w", ctxErr)
		}

		path, pathErr := s.areaPath(a)
		if pathErr != nil {
			return dropped, pathErr
		}

		if removeErr := removeAreaFiles(a, path); removeErr != nil {
			return dropped, removeErr
		}

		dropped = append(dropped, a)
	}

	return dropped, nil
}

// removeAreaFiles removes the staging file at path of area a, and the work
// copy that a swap leaves when it stops before its rename.
func removeAreaFiles(a backup.StagingArea, path string) error {
	if err := removeSnapshotErr(path); err != nil {
		return fmt.Errorf("remove staging area %s: %w", a, err)
	}

	work, err := workCopyPath(path)
	if err != nil {
		return err
	}

	if err = removeSnapshotErr(work); err != nil {
		return fmt.Errorf("remove work copy of staging area %s: %w", a, err)
	}

	return nil
}

// ListRestoreAreas implements backup.RestoreStaging.
func (s *Store) ListRestoreAreas(context.Context) ([]backup.StagingArea, error) {
	return s.listAreas()
}

// listAreas returns the staging areas next to the live database, ordered by
// restore and token.
func (s *Store) listAreas() ([]backup.StagingArea, error) {
	dir := filepath.Dir(s.path)
	prefix := filepath.Base(s.path) + areaInfix

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list staging areas: %w", err)
	}

	var out []backup.StagingArea

	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !e.Type().IsRegular() {
			continue
		}

		m := areaSuffixPattern.FindStringSubmatch(rest)
		if m == nil {
			continue
		}

		token, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			continue
		}

		if a, err := backup.NewStagingArea(backup.RestoreID(m[1]), token); err == nil {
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
