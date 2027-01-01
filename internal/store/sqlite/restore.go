package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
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

// GetRestore implements backup.RestoreOperations.
func (s *Store) GetRestore(ctx context.Context, id backup.RestoreID) (backup.RestoreRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.fetchRestore(ctx, id)
}

// fetchRestore reads one restore row. The caller holds the store lock.
func (s *Store) fetchRestore(ctx context.Context, id backup.RestoreID) (backup.RestoreRecord, error) {
	row, err := s.queries.GetRestore(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return backup.RestoreRecord{}, backup.ErrRestoreNotFound
	}

	if err != nil {
		return backup.RestoreRecord{}, fmt.Errorf("select restore: %w", err)
	}

	return restoreFromRow(row)
}

// ListRestores implements backup.RestoreOperations: every restore row, newest
// first.
func (s *Store) ListRestores(ctx context.Context) ([]backup.RestoreRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListRestores(ctx)
	if err != nil {
		return nil, fmt.Errorf("select restores: %w", err)
	}

	out := make([]backup.RestoreRecord, 0, len(rows))

	for i := range rows {
		r, err := restoreFromRow(db.GetRestoreRow(rows[i]))
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, nil
}

// restoreFromRow converts a restore row into a domain record. Unknown states
// report a corrupt row: every writer validates the state first.
func restoreFromRow(row db.GetRestoreRow) (backup.RestoreRecord, error) {
	var endedAt time.Time

	if row.EndedAtMs.Valid {
		endedAt = codec.FromMillis(row.EndedAtMs.Int64)
	}

	return codec.FromRestoreRow(codec.RestoreRow{
		ID:               row.ID,
		State:            row.State,
		BackupID:         row.BackupID,
		PreBackupID:      row.PreBackupID,
		RequestedBy:      row.RequestedBy,
		Error:            row.Error,
		StartedAtMs:      row.StartedAtMs,
		EndedAtMs:        codec.OptionalMillis(endedAt),
		DevReport:        row.DevReport,
		CleanupWait:      row.CleanupWait,
		CleanupDeferrals: row.CleanupDeferrals,
		DataUnchecked:    row.DataUnchecked != 0,
	})
}

// ApplyStaging implements backup.Applier: it fences the staged file, copies
// the control tables of the live database into it, and swaps it live with
// one file rename. The staged file passed every check in StagePortable, so
// the rename cannot mix two installations. With no staged file it reports
// ErrCorrupt and changes nothing. The fence transaction holds the store lock
// exclusive, so concurrent readers wait out the copy and the rename instead
// of reading a closed handle, and a durable claim cannot land between the
// copy and the swap. Fencing the staged image before the rename means the
// atomic rename carries fenced versions: a crash after the rename cannot
// leave restored data with old failover versions. The staging path clears
// only after a successful swap, so a failed apply keeps the staged file for
// DiscardStaging.
func (s *Store) ApplyStaging(ctx context.Context) error {
	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if s.stagingPath == "" {
		return backup.ErrCorrupt
	}

	plan := swapPlan{
		restore: "", staged: s.stagingPath, keepAccess: false, keepSettings: nil,
		prepare: nil, before: nil, after: nil,
	}
	if _, err := s.swapStaged(ctx, plan); err != nil {
		return err
	}

	s.stagingPath = ""

	return nil
}

// swapPlan is one swap of a staged file into the live database.
type swapPlan struct {
	restore backup.RestoreID
	// staged is the path of the staged file.
	staged string
	// keepAccess keeps the current rows of the access tables.
	keepAccess bool
	// keepSettings lists the keys of the installation settings whose live rows
	// replace the staged rows, with or without keepAccess.
	keepSettings []string
	// prepare runs before the store write lock, on the work copy at work: the
	// first pass of the copy of the durable control tables.
	prepare func(ctx context.Context, work string) error
	// before runs under the store write lock, before the first change that
	// needs the lock: the check of the step fence on the live database.
	before func(ctx context.Context) error
	// after runs in the fence transaction of the staged file, after the copy
	// of the control tables: the record of the step in the staged file, so
	// the rename makes it live with the restored data.
	// kept holds the count of the update leases that the fence expired and the
	// count of the jobs that the swap ended.
	after func(ctx context.Context, tx *sql.Tx, kept backup.KeepAccessResult) error
}

// checkSwapLocked checks the live minimum and the whole staging area before
// any write, including the access tables that a swap can discard.
func (s *Store) checkSwapLocked(ctx context.Context, staged string) error {
	if err := s.checkSwapMinimumLocked(ctx); err != nil {
		return err
	}

	if err := checkSwapHousekeeping(ctx, staged); err != nil {
		return err
	}

	return s.checkSwapDevLocked(ctx, staged)
}

// swapStaged fences the staged file of plan, copies the control tables of
// the live database into it, and swaps it live with one file rename. With
// plan.keepAccess it keeps the current rows of the access tables first. The
// fence transaction holds the store lock exclusive, so concurrent readers
// wait out the copy and the rename instead of reading a closed handle, and a
// durable claim cannot land between the copy and the swap. Fencing the staged
// image before the rename means the atomic rename carries fenced versions: a
// crash after the rename cannot leave restored data with old failover
// versions. It returns the count of the dropped temp_admins rows of a swap
// that keeps the access tables, and the count of the update leases that the
// fence expired.
func (s *Store) swapStaged(ctx context.Context, plan swapPlan) (backup.KeepAccessResult, error) {
	// Each attempt changes its own copy of the staged file. The fence commits
	// to the file that it changes, so a retry after a failed rename must start
	// from the staged file as the backup made it. A second run of the fence on
	// the same file would write its audit entries again, and a retry can decide
	// another way than the failed attempt.
	//
	// The copy comes before the write lock: its time grows with the size of
	// the database, and the lock would hold each write for that time.
	work, err := s.workCopy(ctx, plan.staged)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	// After a successful rename the name is free and the call removes nothing.
	defer removeSnapshot(work)

	if plan.prepare != nil {
		if prepareErr := plan.prepare(ctx, work); prepareErr != nil {
			return backup.KeepAccessResult{}, prepareErr
		}
	}

	// The audit chain record is bookkeeping of this installation: the
	// staged file takes the value of the live database. The control tables
	// stay across the swap with the live rows, so the running restore row
	// stays readable during the swap. Read the chain before the write lock,
	// because the read takes the read lock.
	keep, err := s.liveBookkeeping(ctx)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	keep.restore = plan.restore
	keep.keepAccess = plan.keepAccess

	// Hold the write lock from the fence through the swap, so a durable
	// claim, a control write or a revoke cannot land between the copy of the
	// control tables and the rename. Lock order is stagingMu before mu.
	s.mu.Lock()
	defer s.mu.Unlock()

	if plan.before != nil {
		if beforeErr := plan.before(ctx); beforeErr != nil {
			return backup.KeepAccessResult{}, beforeErr
		}
	}

	// The checks read the file that the rename makes live.
	if checkErr := s.checkSwapLocked(ctx, work); checkErr != nil {
		return backup.KeepAccessResult{}, checkErr
	}

	if keepErr := s.keepOnWorkCopy(ctx, work, plan); keepErr != nil {
		return backup.KeepAccessResult{}, keepErr
	}

	kept, err := s.fenceStagedFile(ctx, work, s.path, keep, s.lastInFence(plan))
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	if err := s.swapDatabaseLocked(ctx, work); err != nil {
		return backup.KeepAccessResult{}, err
	}

	s.dropSwappedGuard(ctx, work)

	// The copy is live now. The staged file has no more use.
	removeSnapshot(plan.staged)

	return kept, nil
}

// lastInFence returns the last function of the fence transaction of plan: the
// record of plan.after, then the hook of the test.
func (s *Store) lastInFence(plan swapPlan) func(ctx context.Context, tx *sql.Tx, kept backup.KeepAccessResult) error {
	return func(ctx context.Context, tx *sql.Tx, kept backup.KeepAccessResult) error {
		if plan.after != nil {
			if err := plan.after(ctx, tx, kept); err != nil {
				return err
			}
		}

		if s.swapBeforeCommitHook != nil {
			return s.swapBeforeCommitHook(ctx)
		}

		return nil
	}
}

// dropSwappedGuard removes the guard file of the staged file work after the
// rename moved work to the live path: the guard file stays at the old name.
// The swap succeeded, and a guard that stays costs one empty file, so a
// failure is a warning and does not fail the restore.
func (s *Store) dropSwappedGuard(ctx context.Context, work string) {
	if err := removeFreeGuard(work); err != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, "remove the guard file of a swapped staging file",
			slog.String("error", err.Error()))
	}
}

// keepOnWorkCopy keeps the live rows of plan in the work copy at work, and
// runs the hook of the test.
func (s *Store) keepOnWorkCopy(ctx context.Context, work string, plan swapPlan) error {
	if err := s.keepLive(ctx, work, plan); err != nil {
		return err
	}

	if s.swapAfterKeepHook != nil {
		return s.swapAfterKeepHook(ctx)
	}

	return nil
}

// workCopy makes a new copy of the staged file at staged with VACUUM INTO and
// returns its path: the file that one swap attempt changes. The caller removes
// it. The staged file does not change.
func (s *Store) workCopy(ctx context.Context, staged string) (string, error) {
	conn, err := openStagedAccess(ctx, staged)
	if err != nil {
		return "", err
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr // Best-effort close of the staging handle.
		}
	}()

	work, err := workCopyPath(staged)
	if err != nil {
		return "", err
	}

	// A stop between VACUUM INTO and the rename leaves the copy. The name is
	// fixed for the staged file, so a retry removes the stale copy here and
	// CleanRestoreAreas removes it with the area. VACUUM INTO refuses a target
	// that exists.
	if clearErr := clearStaleWorkCopy(work); clearErr != nil {
		return "", clearErr
	}

	// modeof gives the copy the mode of the staged file while SQLite writes
	// it. checkWorkCopy sets the mode again after the copy, and it does not
	// rely on this parameter.
	if _, execErr := statementOf(`VACUUM INTO ?`).exec(ctx, conn, vacuumTarget(work, staged)); execErr != nil {
		removeSnapshot(work)

		// The error of the swap goes to the caller without the text of the
		// driver, so the log names the cause, for example a full disk.
		s.logger.LogAttrs(ctx, slog.LevelError, "copy the staged file of a restore",
			slog.String("error", execErr.Error()))

		return "", fmt.Errorf("copy staged file for the swap: %w", backup.ErrExportRead)
	}

	if checkErr := checkWorkCopy(work); checkErr != nil {
		removeSnapshot(work)

		return "", checkErr
	}

	return work, nil
}

// workCopyMode is the mode of the work copy: only the owner reads or writes
// it, whatever the umask of the process.
const workCopyMode os.FileMode = 0o600

// checkWorkCopy checks the file that VACUUM INTO made at path and sets its
// mode. It refuses a file that is not a regular file, such as a symbolic link
// that another process put at the name after the clear, and a file with more
// than one hard link, so the data of the restore cannot reach a file that
// another name holds. The swap renames the file over the live database, so it
// must be the file that this swap made.
//
// Defense in depth: clearStaleWorkCopy refuses the same kinds of file before
// VACUUM INTO. This check stays because another process can put a link at
// the name between that clear and the copy. It does not rely on that clear.
func checkWorkCopy(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("check work copy: %w", backup.ErrExportRead)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("work copy is not a regular file: %w", backup.ErrCorrupt)
	}

	// Defense in depth: the Lstat check above refuses a link at the name, and
	// O_NOFOLLOW refuses it again when the file opens, so a link that another
	// process puts at the name after the Lstat cannot take the mode change.
	// The checks on the open descriptor do not rely on the Lstat.
	return chmodWorkCopy(path, info)
}

// openWorkCopyNoFollow opens the file at path read-only and refuses a link at
// the last name. The directory is a root, so the name cannot leave it.
func openWorkCopyNoFollow(path string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open work copy directory: %w", backup.ErrExportRead)
	}

	f, openErr := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	closeErr := root.Close() // An open file stays valid after its root closes.

	switch {
	case openErr != nil:
		return nil, fmt.Errorf("open work copy: %w", backup.ErrCorrupt)
	case closeErr != nil:
		return nil, errors.Join(
			fmt.Errorf("close work copy directory: %w", backup.ErrExportRead), f.Close(),
		)
	default:
		return f, nil
	}
}

// chmodWorkCopy sets the mode of the work copy on an open descriptor. info is
// the Lstat of path. The checks run on the descriptor, so a link that another
// process puts at the name after the Lstat cannot take the mode change.
func chmodWorkCopy(path string, info os.FileInfo) (result error) {
	f, err := openWorkCopyNoFollow(path)
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := f.Close(); closeErr != nil && result == nil {
			result = fmt.Errorf("close work copy: %w", backup.ErrExportRead)
		}
	}()

	fdInfo, err := f.Stat()
	if err != nil {
		return fmt.Errorf("check work copy: %w", backup.ErrExportRead)
	}

	if !fdInfo.Mode().IsRegular() || !os.SameFile(info, fdInfo) {
		return fmt.Errorf("work copy is not the file that was checked: %w", backup.ErrCorrupt)
	}

	stat, ok := fdInfo.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return fmt.Errorf("work copy has more than one hard link: %w", backup.ErrCorrupt)
	}

	if chmodErr := f.Chmod(workCopyMode); chmodErr != nil {
		return fmt.Errorf("set mode of work copy: %w", backup.ErrExportRead)
	}

	return nil
}

// keepLive keeps the live rows that plan names in the staged file: first the
// rows of the settings keys, then, with plan.keepAccess, the access tables.
// temp_admins is one of the access tables, so the swap takes no staged row.
func (s *Store) keepLive(ctx context.Context, path string, plan swapPlan) error {
	// Defense in depth: the service and the restore route decide which keys a
	// caller may take from a backup; this layer keeps the live row of each
	// named key itself and refuses a key that is not on the list.
	if err := s.keepLiveSettings(ctx, path, plan.keepSettings); err != nil {
		return err
	}

	if !plan.keepAccess {
		return nil
	}

	return s.keepLiveAccessTables(ctx, path)
}

// fenceStagedFile fences the staged file at path, copies the control tables
// of the live database at live into it, and writes the bookkeeping row keep
// of the live database into it, in one transaction. The caller holds the
// store write lock, so the copy has the last committed control rows. It
// opens the file in rollback-journal mode, so no write-ahead-log sidecar
// survives the fence to leak beside the renamed database. It returns what the
// fence changed.
func (s *Store) fenceStagedFile(
	ctx context.Context,
	path, live string,
	keep bookkeeping,
	after func(context.Context, *sql.Tx, backup.KeepAccessResult) error,
) (backup.KeepAccessResult, error) {
	if err := ctx.Err(); err != nil {
		return backup.KeepAccessResult{}, fmt.Errorf("fence staged namespaces: %w", err)
	}

	conn, err := openFencedStaged(path, s.widePolicy())
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	// The connection has the live database attached, so its close goes through
	// the closer of the store.
	if attachErr := attachLiveDatabase(ctx, conn, live); attachErr != nil {
		return backup.KeepAccessResult{}, errors.Join(attachErr, s.closer.close(conn))
	}

	kept, err := applyStagedFence(ctx, conn, s.logger, keep, after)
	if closeErr := s.closer.close(conn); err != nil || closeErr != nil {
		return backup.KeepAccessResult{}, errors.Join(err, closeErr)
	}

	return kept, nil
}

// openFencedStaged opens the staged file at path in rollback-journal mode
// with one pooled connection, so ATTACH holds for the fence. The file must
// exist. Each transaction of the connection begins IMMEDIATE: it takes the
// write lock of each attached database at its start.
func openFencedStaged(path string, live widePolicy) (*sql.DB, error) {
	return openStaged(path, "immediate", live)
}

// openStagedFirstPass opens the staged file at path as openFencedStaged
// does, but each transaction of the connection begins DEFERRED: it takes the
// write lock of a database only at its first write. The first pass of the
// copy of the durable operations and steps writes only the staged file and
// reads the attached live database, so the live database stays open for
// the writes of the store, the renewal of the claim of the restore too.
func openStagedFirstPass(path string, live widePolicy) (*sql.DB, error) {
	return openStaged(path, "deferred", live)
}

// openStaged opens the staged file at path with one pooled connection whose
// transactions begin in the mode txlock. The driver translates its errors, as
// for the connection of the store.
//
// SQLite opens each file of the connection through the private VFS, so the
// rollback journal of the staged file is private to the owner. The attached
// live database uses the same VFS. Its policy is live, because the operator can
// allow a wide mode for the live database. The staged file has no such option,
// so a wide staged file is refused here in each case.
//
// Both databases must not use a rollback journal at the same time: SQLite then
// makes a super-journal for a commit, and the private VFS refuses that file. The
// live database is always in WAL mode, because each connection of the store sets
// this mode.
func openStaged(path, txlock string, live widePolicy) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("fence staged namespaces: %w", err)
	}

	// Defense in depth: the other steps of the restore check the staged file
	// too, and the VFS checks it when the policy of the live database is
	// strict. This check stays so that no write goes to a wide staged file when
	// the operator allows a wide live database. It does not rely on them.
	if fileErr := checkPrivateFiles(databaseFiles(abs)...); fileErr != nil {
		return nil, fmt.Errorf("fence staged namespaces: %w", fileErr)
	}

	query := url.Values{}
	// The staged file must exist: an open never makes a new file in its
	// place, for example after the rename of a swap moved it.
	query.Set("mode", "rw")
	query.Set("_txlock", txlock)
	query.Add("_pragma", "busy_timeout(10000)")
	query.Add("_pragma", "journal_mode(delete)")
	query.Add("_pragma", "foreign_keys(on)")

	dsn, err := withPrivateVFS(
		(&url.URL{Scheme: fileScheme, Path: abs, RawQuery: query.Encode()}).String(), live,
	)
	if err != nil {
		return nil, fmt.Errorf("fence staged namespaces: %w", err)
	}

	conn, err := openGuarded(dsn)
	if err != nil {
		return nil, fmt.Errorf("fence staged namespaces: %w", err)
	}

	// ATTACH holds for one connection, so the pool keeps one.
	conn.SetMaxOpenConns(1)

	return conn, nil
}

// attachLiveDatabase attaches the live database at live as live and pings
// the staged connection.
func attachLiveDatabase(ctx context.Context, conn *sql.DB, live string) error {
	liveAbs, err := filepath.Abs(live)
	if err != nil {
		return fmt.Errorf("fence staged namespaces: %w", err)
	}

	if _, execErr := statementOf(`ATTACH DATABASE ? AS live`).exec(ctx, conn, liveAbs); execErr != nil {
		return fmt.Errorf("fence staged namespaces: attach the live database: %w", execErr)
	}

	if pingErr := conn.PingContext(ctx); pingErr != nil {
		return fmt.Errorf("fence staged namespaces: %w", pingErr)
	}

	return nil
}

// applyStagedFence fences the staged namespaces, writes the bookkeeping row,
// resets the runtime rows, copies the control tables, takes away the access that
// ended before the swap, merges the change holds and ends the open jobs of the backup, in one
// transaction. It returns what it changed.
func applyStagedFence(
	ctx context.Context, conn *sql.DB, logger *slog.Logger, keep bookkeeping,
	after func(context.Context, *sql.Tx, backup.KeepAccessResult) error,
) (backup.KeepAccessResult, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return backup.KeepAccessResult{}, fmt.Errorf("fence staged namespaces: %w", err)
	}

	version, err := fenceStagedNamespaces(ctx, tx)
	if err != nil {
		return backup.KeepAccessResult{}, errors.Join(err, tx.Rollback())
	}

	expired, err := releaseStagedLeases(ctx, tx)
	if err != nil {
		return backup.KeepAccessResult{}, errors.Join(err, tx.Rollback())
	}

	changes, waiting, err := settleStagedRows(ctx, tx, logger, keep)
	if err != nil {
		return backup.KeepAccessResult{}, errors.Join(err, tx.Rollback())
	}

	if err = storeStagedVersionFloor(ctx, tx, version); err != nil {
		return backup.KeepAccessResult{}, errors.Join(err, tx.Rollback())
	}

	ended, err := endRestoredJobs(ctx, tx, keep.restore)
	if err != nil {
		return backup.KeepAccessResult{}, errors.Join(err, tx.Rollback())
	}
	kept := changes
	kept.ExpiredUpdateLeases = expired
	kept.Jobs = ended
	kept.Notifications = waiting

	if after != nil {
		if afterErr := after(ctx, tx, kept); afterErr != nil {
			return backup.KeepAccessResult{}, errors.Join(afterErr, tx.Rollback())
		}
	}

	if err := tx.Commit(); err != nil {
		return backup.KeepAccessResult{}, fmt.Errorf("fence staged namespaces: %w", err)
	}

	return kept, nil
}

// fenceStagedNamespaces gives every staged namespace one new failover version,
// in tx, and returns it. The version is above each version that this
// installation used and above each version in the backup, so a write that read
// a version before the restore stays fenced. The highest version that is used
// is in two places: the live namespaces, and the installation row, which also
// covers the namespaces that an earlier restore removed. The installation row
// of the staged file does not count: it is not a row of this installation.
//
// No live version changes between the read and the swap: the transaction holds
// the write lock of the live database, and the swap holds the store lock.
func fenceStagedNamespaces(ctx context.Context, tx *sql.Tx) (int64, error) {
	const highest = `SELECT MAX(
		(SELECT COALESCE(MAX(s.failover_version), 0) FROM main.namespaces AS s),
		(SELECT COALESCE(MAX(l.failover_version), 0) FROM live.namespaces AS l),
		(SELECT i.failover_version_floor FROM live.installation AS i WHERE i.id = 1))`

	var used int64

	if err := statementOf(highest).queryRow(ctx, tx).Scan(&used); err != nil {
		return 0, fmt.Errorf("read the highest failover version: %w", err)
	}

	version, err := codec.NextFailoverVersion(used)
	if err != nil {
		return 0, fmt.Errorf("fence staged namespaces: %w", err)
	}

	_, err = statementOf(`UPDATE main.namespaces SET failover_version = ?`).exec(ctx, tx, version)
	if err != nil {
		return 0, fmt.Errorf("fence staged namespaces: %w", err)
	}

	return version, nil
}

// storeStagedVersionFloor stores version as the highest failover version that
// the installation used, in tx. A later restore gives a version above it, and
// a later namespace does not start below it.
func storeStagedVersionFloor(ctx context.Context, tx *sql.Tx, version int64) error {
	const raise = `UPDATE main.installation SET failover_version_floor = ? WHERE id = 1`

	res, err := statementOf(raise).exec(ctx, tx, version)
	if err != nil {
		return fmt.Errorf("store the highest failover version: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store the highest failover version: %w", err)
	}

	if n != 1 {
		return fmt.Errorf("store the highest failover version: %w", errNoInstallationRow)
	}

	return nil
}

// errNoInstallationRow reports a staged file without its installation row.
var errNoInstallationRow = errors.New("the installation row is missing")

// settleStagedRows writes the bookkeeping row, resets the runtime rows, copies
// the control tables, settles access, derives the rows that a backup leaves
// out and merges the holds, in tx and in this order. It returns the changes,
// including the held units, and the counts of waiting notifications.
func settleStagedRows(
	ctx context.Context, tx *sql.Tx, logger *slog.Logger, keep bookkeeping,
) (backup.KeepAccessResult, backup.EndedNotifications, error) {
	if err := writeStagedBookkeeping(ctx, tx, keep); err != nil {
		return backup.KeepAccessResult{}, backup.EndedNotifications{}, err
	}

	waiting, waitErr := resetStagedWork(ctx, tx)
	if waitErr != nil {
		return backup.KeepAccessResult{}, backup.EndedNotifications{}, waitErr
	}

	if err := copyControlTablesWithFactors(ctx, tx, keep); err != nil {
		return backup.KeepAccessResult{}, backup.EndedNotifications{}, err
	}

	changes, err := settleStagedAccess(ctx, tx, keep.restore)
	if err != nil {
		return backup.KeepAccessResult{}, backup.EndedNotifications{}, err
	}

	if deriveErr := deriveRestoredRows(ctx, tx, logger, keep.restore); deriveErr != nil {
		return backup.KeepAccessResult{}, backup.EndedNotifications{}, deriveErr
	}

	held, err := mergeChangeHolds(ctx, tx)
	if err != nil {
		return backup.KeepAccessResult{}, backup.EndedNotifications{}, err
	}
	changes.HeldUnits = held

	return changes, waiting, nil
}

// resetStagedWork resets the runtime rows of the staged file and ends the
// notifications that waited in the backup, in tx. It returns the count of what
// waited.
func resetStagedWork(ctx context.Context, tx *sql.Tx) (backup.EndedNotifications, error) {
	if err := resetStagedRuntimeRows(ctx, tx); err != nil {
		return backup.EndedNotifications{}, err
	}

	return endWaitingNotifications(ctx, tx)
}

// settleStagedAccess takes away the access that the staged access tables must
// not give after the swap, in tx. It returns what it did with the runners,
// the join tokens, the retracted profile revisions, the removed content and
// the signing keys.
func settleStagedAccess(
	ctx context.Context, tx *sql.Tx, restore backup.RestoreID,
) (backup.KeepAccessResult, error) {
	// The staged access tables come from the backup. Apply again the
	// revocations that ran in this stay in maintenance mode, so the swap does not
	// bring back a session or a token that an operator ended. The swap must
	// not lower the working break-glass count below the floor.
	if err := replayStagedRevocations(ctx, tx, restore); err != nil {
		return backup.KeepAccessResult{}, err
	}

	runners, err := carryRunnerChanges(ctx, tx, restore)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	// Remove again what a person removed after the backup.
	shreds, err := applyShreds(ctx, tx, restore)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	retractions, err := carryRetractions(ctx, tx, restore)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	issuer, err := carryIssuerKeys(ctx, tx, restore)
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

	return kept, endStagedSessions(ctx, tx, restore)
}

// endStagedSessions ends each console session in the restore transaction
// and records one audit entry if it changed a row. It runs after replay of
// the revocations, so the time and reason of an earlier end survive.
// The restore drops the session key ring that opened sign-in cookies.
//
// Defense in depth: the replay ends the sessions that were revoked in this
// stay in maintenance mode, and the empty session key ring ends the access
// cookies. This end stays and does not rely on them.
func endStagedSessions(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) error {
	const (
		end = `UPDATE main.sessions SET ended_at_ms = ?, end_reason = ? WHERE ended_at_ms IS NULL`
	)

	q := db.New(tx)

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return err
	}

	sessions, err := execCount(ctx, tx, end, nowMs, string(session.ReasonRestore))
	if err != nil {
		return fmt.Errorf("end restored sessions: %w", err)
	}

	if sessions == 0 {
		return nil
	}

	entry := backup.EndedSessionsEntry(restore, sessions, 0, codec.FromMillis(nowMs))
	if _, err := appendAuditEntry(ctx, q, entry); err != nil {
		return fmt.Errorf("append ended sessions entry: %w", err)
	}

	return nil
}

// execCount runs the statement text with args in tx and returns the count of
// the rows that it changed.
func execCount(ctx context.Context, tx *sql.Tx, text string, args ...any) (int64, error) {
	res, err := statementOf(text).exec(ctx, tx, args...)
	if err != nil {
		return 0, err
	}

	count, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count the changed rows: %w", err)
	}

	return count, nil
}

// releaseStagedLeases releases the locks of the workspaces, ends the upload
// capabilities of the configuration versions and expires the leases of the
// running updates that the staged file holds from before the restore, in tx. It
// returns the count of the expired update leases.
func releaseStagedLeases(ctx context.Context, tx *sql.Tx) (int64, error) {
	if err := releaseStagedWorkspaceLocks(ctx, tx); err != nil {
		return 0, err
	}

	if err := endStagedConfigUploads(ctx, tx); err != nil {
		return 0, err
	}

	return expireStagedUpdateLeases(ctx, tx)
}

// endStagedConfigUploads ends the upload capability of every configuration
// version of the staged file, in tx. A version that waits in the backup can
// have taken a content after the backup. With its old end, the capability would
// take a second content.
func endStagedConfigUploads(ctx context.Context, tx *sql.Tx) error {
	const end = `UPDATE main.configuration_versions SET upload_expires_at_ms = 0 WHERE upload_expires_at_ms <> 0`

	if _, err := statementOf(end).exec(ctx, tx); err != nil {
		return fmt.Errorf("end staged configuration uploads: %w", err)
	}

	return nil
}

// releaseStagedWorkspaceLocks releases every workspace lock of the staged
// file, in tx, and clears the lock on the inventory entry of each workspace.
// The client picks the lock ID, so the ID alone cannot tell a lock from before
// the restore from a lock after it. A client that holds a lock from before
// the restore must take a new lock and read the restored state first. A lock
// that an earlier restore set stays: no client holds it, and only a person who
// examined the workspace ends it.
func releaseStagedWorkspaceLocks(ctx context.Context, tx *sql.Tx) error {
	if err := keepRestoreLocks(ctx, tx); err != nil {
		return err
	}

	const release = `UPDATE main.workspaces
SET lock_id = '', lock_holder = '', lock_reason = '', lock_token_id = '', lock_job_id = '', locked_at_ms = 0
WHERE (lock_id <> '' OR lock_holder <> '') AND lock_holder <> ?`

	if _, err := statementOf(release).exec(ctx, tx, workspace.RestoreLockHolder); err != nil {
		return fmt.Errorf("release staged workspace locks: %w", err)
	}

	const clearInventory = `UPDATE main.inventory
SET lock_holder = NULL, lock_since_ms = NULL, lock_operation = NULL
WHERE tool = ?`

	if _, err := statementOf(clearInventory).exec(ctx, tx, workspaceInventoryTool); err != nil {
		return fmt.Errorf("clear staged workspace inventory locks: %w", err)
	}

	return nil
}

// expireStagedUpdateLeases expires the lease of every running update of the
// staged file, in tx, and returns the count of the expired leases. The backup
// holds the lease columns of an update that ran when the backup was made, and
// the restore writes them back. Without this step the CLI that holds the lease
// token from before the restore could save checkpoints and renew its lease
// again. The update stays running and keeps its stack locked, as for any
// update whose lease ran out: an operator ends it with a cancel, which builds
// the journal. The digest stays, so a retried completion still finds its
// record.
func expireStagedUpdateLeases(ctx context.Context, tx *sql.Tx) (int64, error) {
	const expire = `UPDATE main.updates
SET lease_expires_at_ms = 0, revision = revision + 1
WHERE status = ?`

	res, err := statementOf(expire).exec(ctx, tx, string(stack.StatusRunning))
	if err != nil {
		return 0, fmt.Errorf("expire staged update leases: %w", err)
	}

	expired, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count staged update leases: %w", err)
	}

	return expired, nil
}

// resetStagedRuntimeRows clears the audit sink cursors and leases of the
// staged file, in tx: the restored log can reuse sequences that a sink
// already holds, and a restored cursor can point past the restored entries.
// A reset makes every sink receive the restored log again from its first
// entry. A restored lease could block that reship, so the reset releases
// every lease too. The control tables stay across the swap with the live
// rows, so no running backup or restore row needs failing.
func resetStagedRuntimeRows(ctx context.Context, tx *sql.Tx) error {
	if _, err := statementOf(`DELETE FROM main.audit_sink_cursors`).exec(ctx, tx); err != nil {
		return fmt.Errorf("reset staged audit sink cursors: %w", err)
	}

	if _, err := statementOf(`DELETE FROM main.audit_sink_leases`).exec(ctx, tx); err != nil {
		return fmt.Errorf("reset staged audit sink leases: %w", err)
	}

	return nil
}

// deriveUnitState records the state version of every unit of the staged file
// in unit_state, in tx: a restore derives the version from the restored rows
// and brings no stored version back. A workspace takes the state version that
// its row makes current, a stack the digest of its last checkpoint.
//
// A restored version is not final: it predates the delivery of any waiting
// job, so the final fields stay empty and a write-back job that waits for a
// state version keeps waiting. The write is one statement for the workspaces
// and one for the stacks, through the one writer of unit_state.
func deriveUnitState(ctx context.Context, tx *sql.Tx, logger *slog.Logger) error {
	return publishUnitState(ctx, db.New(tx), unitStateWrite{
		kind: unitStateWriteRestore, nsName: "", unitID: "", version: "", final: false,
		origin: identity.StateOrigin{Job: "", Commit: ""}, atMs: 0, exec: tx, logger: logger,
	})
}

// deriveRestoredRows writes the rows that a restore derives from the
// restored rows of the staged file, in tx: the state version of each unit, the
// claim touches of the restore, and the end of each self-service revision in
// flight.
func deriveRestoredRows(ctx context.Context, tx *sql.Tx, logger *slog.Logger, restore backup.RestoreID) error {
	if err := deriveUnitState(ctx, tx, logger); err != nil {
		return err
	}

	if err := deriveClaimTouches(ctx, tx); err != nil {
		return err
	}

	// The copy of the control tables is done, so an operation that this step
	// starts stays.
	return endRestoredSelfService(ctx, db.New(tx), restore)
}

// deriveClaimTouches records, in tx, one touch of every address for each
// workspace of the staged file that has a state version. A restore empties the
// touches and brings none back, so without this touch a claim with a base
// before the restore would pass the touched-base check. The touch names the
// current version, or the version that was finalized last when no version is
// current, and the latest finalize time of the workspace, at least 1. So a
// claim on any other version of the staged file is stale, a claim on the
// current version is not, and a version that commits after the restore gets a
// later finalize time. The write is one statement. The touches table of the
// staged file is empty, so each touch is the first of its workspace.
func deriveClaimTouches(ctx context.Context, tx *sql.Tx) error {
	const insert = `INSERT INTO main.workspace_claim_touches
    (workspace_id, seq, version_id, addresses, finalized_at_ms, all_addresses)
    SELECT w.id, 1,
        CASE WHEN w.current_state_version_id <> '' THEN w.current_state_version_id ELSE
            (SELECT l.id FROM main.state_versions AS l WHERE l.workspace_id = w.id
             ORDER BY l.finalized_at_ms DESC, l.id ASC LIMIT 1) END,
        '[]',
        max(1, (SELECT COALESCE(MAX(l.finalized_at_ms), 0) FROM main.state_versions AS l
                WHERE l.workspace_id = w.id)),
        1
    FROM main.workspaces AS w
    WHERE EXISTS (SELECT 1 FROM main.state_versions AS l WHERE l.workspace_id = w.id)`

	if _, err := statementOf(insert).exec(ctx, tx); err != nil {
		return fmt.Errorf("record the claim touches of the restore: %w", err)
	}

	return nil
}

// writeStagedBookkeeping writes the bookkeeping row keep of the live
// database into the staged file, in tx.
func writeStagedBookkeeping(ctx context.Context, tx *sql.Tx, keep bookkeeping) error {
	// The swap replaces the log, so the copy of the record sets
	// log_replaced: the server compares the restored log with the state,
	// also after a crash. The copy keeps no migration: a new approval
	// starts it again. The copy keeps entered_maintenance false: the chain
	// enters maintenance mode again when it still waits.
	const keepChain = `INSERT INTO main.audit_chain_state (id, state, changed_at_ms, changed_by, pending, entered_maintenance, log_replaced, migrating_at_ms)
    VALUES (1, ?, ?, ?, ?, 0, 1, 0)
    ON CONFLICT (id) DO UPDATE SET state = excluded.state, changed_at_ms = excluded.changed_at_ms,
        changed_by = excluded.changed_by, pending = excluded.pending, entered_maintenance = 0,
        log_replaced = 1, migrating_at_ms = 0`

	chain := keep.chain

	_, err := statementOf(keepChain).exec(ctx, tx, string(chain.State), codec.Millis(chain.ChangedAt), chain.ChangedBy,
		chain.Pending)
	if err != nil {
		return fmt.Errorf("keep audit chain state: %w", err)
	}

	return nil
}

// BumpFailoverVersions implements backup.Fencer: it increments the failover
// version of every namespace by one (ADR 38 decision 7) and returns the count
// of namespaces bumped, so leases and locks from before the restore stop
// working.
func (s *Store) BumpFailoverVersions(ctx context.Context) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	n, err := s.queries.BumpFailoverVersions(ctx)
	if err != nil {
		return 0, fmt.Errorf("bump failover versions: %w", err)
	}

	return n, nil
}

// bookkeeping holds the row of the live database that a swap keeps: the
// audit chain record. The control tables stay across the swap with the live
// rows, so the installation state needs no separate copy.
type bookkeeping struct {
	restore backup.RestoreID
	chain   audit.ChainRecord
	// keepAccess is true for a swap that keeps the access tables of the live
	// database. It is not a row: the fence reads it to choose the steps of
	// the second factors.
	keepAccess bool
}

// liveBookkeeping reads the row of the live database that a swap keeps.
func (s *Store) liveBookkeeping(ctx context.Context) (bookkeeping, error) {
	chain, err := s.ChainRecord(ctx)
	if err != nil {
		return bookkeeping{}, err
	}

	return bookkeeping{restore: "", chain: chain, keepAccess: false}, nil
}

// durableOperationColumns lists the columns of durable_operations.
const durableOperationColumns = `id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, ` +
	`last_error, claim_owner, claim_token, claim_expires_at_ms, cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, ` +
	`updated_at_ms, required_labels, avoid_owners, avoid_until_ms`

// durableStepColumns lists every column of durable_steps, for the copy of the
// control tables.
const durableStepColumns = `operation_id, name, seq, result, done_at_ms`

// qualifiedColumns returns the comma-separated columns, each qualified with
// alias. columns and alias are fixed names of this file.
func qualifiedColumns(columns, alias string) string {
	parts := strings.Split(columns, ",")
	for i := range parts {
		parts[i] = alias + "." + strings.TrimSpace(parts[i])
	}

	return strings.Join(parts, ", ")
}

// durableBulkCopy is the first pass of the copy of the durable operations and
// steps: it replaces their rows in the staged file (main) with the rows of
// the live database (live). The swap runs it before the store write lock, so
// the claim of the restore stays renewable, and its rows can be older than
// the last committed rows. The second pass in keepControlStatements, under
// the lock, makes them equal.
func durableBulkCopy() []string {
	return []string{
		`DELETE FROM main.durable_steps`,
		`DELETE FROM main.durable_operations`,
		`INSERT INTO main.durable_operations (` + durableOperationColumns + `) ` +
			`SELECT ` + durableOperationColumns + ` FROM live.durable_operations`,
		`INSERT INTO main.durable_steps (` + durableStepColumns + `) ` +
			`SELECT ` + durableStepColumns + ` FROM live.durable_steps`,
	}
}

// durableScheduleColumns lists every column of durable_schedules, for the
// copy of the control tables.
const durableScheduleColumns = `name, interval_ms, next_run_at_ms, last_claimed_at_ms`

// backupColumns lists the columns of backups, for the copy of the control
// tables.
const backupColumns = `id, state, started_at_ms, ended_at_ms, target, error, attempt`

// restoreColumns lists the columns of restores, for the copy of the control
// tables.
const restoreColumns = `id, state, backup_id, pre_backup_id, requested_by, started_at_ms, ended_at_ms, error, dev_report, ` +
	`maintenance_entered, maintenance_entry, maintenance_leaves, audit_events, cleanup_deferrals, cleanup_wait, swap_tries, data_unchecked`

// installationColumns lists the columns of installation, for the copy of the
// control tables. The counts of the entries and the leaves of maintenance
// mode are of the live data: the counts of the backup would make an old stay
// look like the stay that is on.
const installationColumns = `id, state, kind, housekeeping_installed_at_ms, failover_version_floor, maintenance_entries, maintenance_leaves`

// keepControlStatements replace the rows of each table of
// backup.ControlTables in the staged file (main) with the rows of the live
// database (live): the deletes run children first, the copies parents
// first. A restore keeps the control tables of the live database: the claim
// tokens of durable operations only grow, and the installation, backups and
// restores rows describe this installation, so the running restore stays
// readable during the swap.
//
// The durable operations and steps grow with the age of the installation, so
// their copy is the second pass of durableBulkCopy: it deletes each staged
// row that no live row equals in all columns, and inserts each live row whose
// key the staged file does not hold. A delete of an operation deletes its
// steps too. After the pass, the rows are equal in the two files, whatever
// rows the first pass left, so the work under the store write lock does not
// grow with the count of rows that did not change.
//
//nolint:gochecknoglobals // A fixed list of SQL statements: Go has no constant slices.
var keepControlStatements = []string{
	`DELETE FROM main.durable_operations AS t WHERE NOT EXISTS (SELECT 1 FROM live.durable_operations AS l ` +
		`WHERE l.id = t.id AND (` + qualifiedColumns(durableOperationColumns, "l") + `) IS (` +
		qualifiedColumns(durableOperationColumns, "t") + `))`,
	`DELETE FROM main.durable_steps AS t WHERE NOT EXISTS (SELECT 1 FROM live.durable_steps AS l ` +
		`WHERE l.operation_id = t.operation_id AND l.name = t.name AND (` +
		qualifiedColumns(durableStepColumns, "l") + `) IS (` + qualifiedColumns(durableStepColumns, "t") + `))`,
	`DELETE FROM main.durable_schedules`,
	`DELETE FROM main.sign_in_failures`,
	`DELETE FROM main.mfa_totp_attempts`,
	`DELETE FROM main.audit_chain_check`,
	`DELETE FROM main.audit_chain_mark`,
	`DELETE FROM main.backups`,
	`DELETE FROM main.restores`,
	`DELETE FROM main.installation`,
	`DELETE FROM main.runner_claims`,
	`DELETE FROM main.runner_handoff_tokens`,
	`DELETE FROM main.runner_sessions`,
	`DELETE FROM main.runner_nonces`,
	`DELETE FROM main.maintenance_revocations`,
	`DELETE FROM main.instance_versions`,
	`DELETE FROM main.audit_signing_keys`,
	`DELETE FROM main.bootstrap_tokens`,
	`DELETE FROM main.bootstrap_token_hashing`,
	`DELETE FROM main.store_checks`,
	`DELETE FROM main.blob_delete_leases`,
	`DELETE FROM main.name_locks`,
	`DELETE FROM main.name_lock_key`,
	`DELETE FROM main.used_assertions`,
	`DELETE FROM main.used_tickets`,
	`INSERT INTO main.durable_operations (` + durableOperationColumns + `) ` +
		`SELECT ` + qualifiedColumns(durableOperationColumns, "l") + ` FROM live.durable_operations AS l ` +
		`WHERE NOT EXISTS (SELECT 1 FROM main.durable_operations AS t WHERE t.id = l.id)`,
	`INSERT INTO main.durable_steps (` + durableStepColumns + `) ` +
		`SELECT ` + qualifiedColumns(durableStepColumns, "l") + ` FROM live.durable_steps AS l ` +
		`WHERE NOT EXISTS (SELECT 1 FROM main.durable_steps AS t ` +
		`WHERE t.operation_id = l.operation_id AND t.name = l.name)`,
	`INSERT INTO main.durable_schedules (` + durableScheduleColumns + `) ` +
		`SELECT ` + durableScheduleColumns + ` FROM live.durable_schedules`,
	`INSERT INTO main.sign_in_failures (` + signInFailureColumns + `) ` +
		`SELECT ` + signInFailureColumns + ` FROM live.sign_in_failures`,
	// A TOTP attempt names the factor of its person. The copy keeps the
	// attempts of each person who has a factor in the staged file, and names
	// that factor, so the foreign key holds. A reservation that names another
	// factor ID is refused at its use, so the copy makes no attempt valid.
	// A swap that keeps the access tables holds the live factors, so the copy
	// changes no attempt there.
	`INSERT INTO main.mfa_totp_attempts (` + totpAttemptColumns + `) ` +
		`SELECT t.id, t.person_id, ` + stagedTOTPFactorOf("t") + `, t.count, t.at_ms, t.expires_at_ms, ` +
		`t.consumed_at_ms FROM live.mfa_totp_attempts t WHERE ` + stagedTOTPFactorOf("t") + ` IS NOT NULL`,
	`INSERT INTO main.audit_chain_check (` + auditChainCheckColumns + `) ` +
		`SELECT ` + auditChainCheckColumns + ` FROM live.audit_chain_check`,
	`INSERT INTO main.audit_chain_mark (` + auditChainMarkColumns + `) ` +
		`SELECT ` + auditChainMarkColumns + ` FROM live.audit_chain_mark`,
	`INSERT INTO main.backups (` + backupColumns + `) ` +
		`SELECT ` + backupColumns + ` FROM live.backups`,
	`INSERT INTO main.restores (` + restoreColumns + `) ` +
		`SELECT ` + restoreColumns + ` FROM live.restores`,
	`INSERT INTO main.installation (` + installationColumns + `) ` +
		`SELECT ` + installationColumns + ` FROM live.installation`,
	`INSERT INTO main.runner_claims (` + runnerClaimColumns + `) ` +
		`SELECT ` + runnerClaimColumns + ` FROM live.runner_claims`,
	// A handoff token and a job session name the runner of the claim of a
	// live durable operation. The restored data can predate that runner, so
	// the copy keeps the credential only while the staged file holds its
	// runner: a credential of a runner that the restored data does not hold
	// names no runner, and a later use must fail as unknown, never with a
	// store error.
	`INSERT INTO main.runner_handoff_tokens (` + runnerHandoffColumns + `) ` +
		`SELECT ` + runnerHandoffColumns + ` FROM live.runner_handoff_tokens t ` +
		`WHERE EXISTS (SELECT 1 FROM main.runners r WHERE r.id = t.runner_id)`,
	`INSERT INTO main.runner_sessions (` + runnerSessionColumns + `) ` +
		`SELECT ` + runnerSessionColumns + ` FROM live.runner_sessions t ` +
		`WHERE EXISTS (SELECT 1 FROM main.runners r WHERE r.id = t.runner_id)`,
	`INSERT INTO main.runner_nonces (` + runnerNonceColumns + `) ` +
		`SELECT ` + runnerNonceColumns + ` FROM live.runner_nonces`,
	`INSERT INTO main.maintenance_revocations (` + revocationColumns + `) ` +
		`SELECT ` + revocationColumns + ` FROM live.maintenance_revocations`,
	`INSERT INTO main.instance_versions (id, binary_version, started_at_ms) ` +
		`SELECT id, binary_version, started_at_ms FROM live.instance_versions`,
	`INSERT INTO main.audit_signing_keys (key_id, public_key, recorded_at_ms, recorded_by) ` +
		`SELECT key_id, public_key, recorded_at_ms, recorded_by FROM live.audit_signing_keys`,
	`INSERT INTO main.bootstrap_tokens (id, position, verifier, recorded_at_ms, recorded_by) ` +
		`SELECT id, position, verifier, recorded_at_ms, recorded_by FROM live.bootstrap_tokens`,
	`INSERT INTO main.bootstrap_token_hashing (id, salt, memory_kib, iterations, parallelism) ` +
		`SELECT id, salt, memory_kib, iterations, parallelism FROM live.bootstrap_token_hashing`,
	`INSERT INTO main.store_checks (id, target, state, requested_by, started_at_ms, ended_at_ms, error, report) ` +
		`SELECT id, target, state, requested_by, started_at_ms, ended_at_ms, error, report FROM live.store_checks`,
	`INSERT INTO main.blob_delete_leases (holder, expires_at_ms) ` +
		`SELECT holder, expires_at_ms FROM live.blob_delete_leases`,
	`INSERT INTO main.name_locks (` + nameLockColumns + `) SELECT ` + nameLockColumns + ` FROM live.name_locks`,
	`INSERT INTO main.name_lock_key (id, key) SELECT id, key FROM live.name_lock_key`,
	`INSERT INTO main.used_assertions (provider_id, assertion_digest, until_ms) ` +
		`SELECT provider_id, assertion_digest, until_ms FROM live.used_assertions`,
	`INSERT INTO main.used_tickets (provider_id, ticket_digest, until_ms) ` +
		`SELECT provider_id, ticket_digest, until_ms FROM live.used_tickets`,
}

// nameLockColumns lists every column of name_locks, for the copy of the
// control tables. A restore keeps the live counts and the live key of their
// names, so a restore never ends a lock and never changes the digests of the
// names.
const nameLockColumns = `scope, name, sub, failures, locked_until_ms, level, last_failure_ms, ` +
	`last_lock_end_ms, reset_after_ms`

// The columns of the control tables of the runner protocol, for the copy of
// the control tables. A restore keeps the live handoff tokens and job
// sessions, because they name the claims of the live durable operations, and
// drops the ones whose runner the restored data does not hold.
const (
	runnerClaimColumns   = `operation_id, token, claimed_at_ms, job_id, phase`
	runnerHandoffColumns = `sha256, operation_id, token, runner_id, kind, issued_at_ms, expires_at_ms, used_at_ms`
	runnerSessionColumns = `id, operation_id, token, runner_id, kind, key_public, key_created_at_ms, created_at_ms, ` +
		`step_uid, step_gid`
	runnerNonceColumns = `subject, nonce, expires_at_ms`
)

// revocationColumns lists every column of maintenance_revocations, for the
// copy of the control tables.
const revocationColumns = `id, kind, target, end_reason, actor, object, at_ms`

// totpAttemptColumns lists every column of mfa_totp_attempts, for the copy of
// the control tables.
const totpAttemptColumns = `id, person_id, totp_id, count, at_ms, expires_at_ms, consumed_at_ms`

// stagedTOTPFactorOf returns the SQL expression of the staged factor of the
// person of the live attempt row alias: the factor that the attempt names
// when the staged file holds it for the same person, else the active factor
// of the person, else the pending one. The expression is NULL when the staged
// file holds no factor of the person. alias is a fixed name of this file.
func stagedTOTPFactorOf(alias string) string {
	return `COALESCE((SELECT f.id FROM main.mfa_totp_factors f WHERE f.id = ` + alias + `.totp_id AND f.person_id = ` +
		alias + `.person_id), (SELECT f.id FROM main.mfa_totp_factors f WHERE f.person_id = ` + alias +
		`.person_id ORDER BY f.pending, f.id LIMIT 1))`
}

// signInFailureColumns lists every column of sign_in_failures, for the copy
// of the control tables.
const signInFailureColumns = `source, window_end_ms, count`

// auditChainCheckColumns lists every column of audit_chain_check, for the
// copy of the control tables.
const auditChainCheckColumns = `id, checked_at_ms, invalid`

// auditChainMarkColumns lists every column of audit_chain_mark, for the copy
// of the control tables.
const auditChainMarkColumns = `scope, epoch, sequence, marked_at_ms`

// copyControlTables runs keepControlStatements in tx, which holds the live
// database attached as live, and records the runner credentials that the
// copy does not keep. It reads them before the copy: the copy drops them, so
// this read is the only record of them.
func copyControlTables(ctx context.Context, tx *sql.Tx) error {
	dropped, err := droppedRunnerCredentials(ctx, tx)
	if err != nil {
		return err
	}

	for _, stmt := range keepControlStatements {
		if _, err := statementOf(stmt).exec(ctx, tx); err != nil {
			return fmt.Errorf("keep control tables: %w", err)
		}
	}

	return appendDroppedRunnerCredentials(ctx, tx, dropped)
}

// droppedRunnerCredentials returns the live handoff tokens and job sessions
// whose runner the staged file does not hold. It reads them in tx, which
// holds the live database attached as live, before the copy replaces the
// tables. The runner IDs come back sorted and with no repetition.
func droppedRunnerCredentials(ctx context.Context, tx *sql.Tx) (backup.DroppedRunnerCredentials, error) {
	const tokens = `SELECT t.runner_id FROM live.runner_handoff_tokens t
WHERE NOT EXISTS (SELECT 1 FROM main.runners r WHERE r.id = t.runner_id)`

	const sessions = `SELECT t.runner_id FROM live.runner_sessions t
WHERE NOT EXISTS (SELECT 1 FROM main.runners r WHERE r.id = t.runner_id)`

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
func runnerIDsOf(ctx context.Context, tx *sql.Tx, query string) ([]string, error) {
	var out []string

	if err := readRunnerIDs(ctx, tx, query, &out); err != nil {
		return nil, err
	}

	return out, nil
}

// readRunnerIDs runs query in tx and appends the runner_id of every row to
// out. It returns the close error of the rows too.
func readRunnerIDs(ctx context.Context, tx *sql.Tx, query string, out *[]string) (err error) {
	rows, queryErr := statementOf(query).query(ctx, tx)
	if queryErr != nil {
		return fmt.Errorf("read dropped runner credentials: %w", queryErr)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close dropped runner credentials: %w", closeErr))
		}
	}()

	for rows.Next() {
		var id string

		if scanErr := rows.Scan(&id); scanErr != nil {
			return fmt.Errorf("read dropped runner credentials: %w", scanErr)
		}

		*out = append(*out, id)
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read dropped runner credentials: %w", rowsErr)
	}

	return nil
}

// appendDroppedRunnerCredentials appends the audit entry of the dropped
// runner credentials in tx, which holds the staged file, after the copy
// replaced the rows of the staged file. It writes no entry when the copy
// dropped nothing. The entry follows the chain state that the swap kept.
func appendDroppedRunnerCredentials(
	ctx context.Context, tx *sql.Tx, dropped backup.DroppedRunnerCredentials,
) error {
	if dropped.Empty() {
		return nil
	}

	q := db.New(tx)

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return err
	}

	if _, err := appendAuditEntry(ctx, q, dropped.Entry(codec.FromMillis(nowMs))); err != nil {
		return fmt.Errorf("append dropped runner credentials entry: %w", err)
	}

	return nil
}

// workCopySuffix joins the name of a staged file and the name of its work copy.
// The name does not match the name of a staging area, so no listing takes the
// copy for an area.
const workCopySuffix = "-swap"

// workCopyPath returns the path of the work copy of the staged file at staged:
// the same name with workCopySuffix, in the same directory.
func workCopyPath(staged string) (string, error) {
	dir := filepath.Dir(staged)
	name := filepath.Base(staged) + workCopySuffix
	path := filepath.Join(dir, name)

	// Defense in depth: the name of the staged file holds no separator, so the
	// copy stays in the directory of the live database. This check stays so
	// that a change of the name rule cannot leave that directory. It does not
	// rely on areaPath.
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel != name || strings.ContainsRune(rel, filepath.Separator) {
		return "", fmt.Errorf("work copy of %q: %w", filepath.Base(staged), backup.ErrInvalidRestoreID)
	}

	return path, nil
}

// clearStaleWorkCopy removes a work copy that an earlier attempt left. It
// refuses a symbolic link or any file that is not a regular file, so a link
// that another process put at the name cannot make the swap remove or write
// the file that the link names.
func clearStaleWorkCopy(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		info, err := os.Lstat(name)

		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("check stale work copy: %w", backup.ErrExportRead)
		case !info.Mode().IsRegular():
			return fmt.Errorf("stale work copy is not a regular file: %w", backup.ErrCorrupt)
		default:
		}

		if rmErr := os.Remove(name); rmErr != nil {
			return fmt.Errorf("remove stale work copy: %w", backup.ErrExportRead)
		}
	}

	return nil
}

// copyControlTablesWithFactors runs the step of the second factors, copies the
// control tables and appends the entries of the step, in tx. The step reads
// the live rows before the copy replaces the attempts of the staged file.
// keep.keepAccess chooses the step.
func copyControlTablesWithFactors(ctx context.Context, tx *sql.Tx, keep bookkeeping) error {
	var (
		mfa backup.MFARestore
		err error
	)

	if keep.keepAccess {
		err = keepRecoveryCodes(ctx, tx)
	} else {
		mfa, err = replaceAccessFactors(ctx, tx)
	}

	if err != nil {
		return err
	}

	if err := copyControlTables(ctx, tx); err != nil {
		return err
	}

	return appendMFARestore(ctx, tx, mfa)
}

// replaceAccessFactors runs the step of the second factors in tx, which holds the
// staged file as main and the live database as live, before the copy of the
// control tables, for a swap that replaces the access tables: it carries the
// live lock state of each person into the restored TOTP factors and leaves
// the recovery codes empty. It returns the record of the audit entries. The
// count of the removed recovery codes lives only here, never in
// copyControlTables, so a swap that keeps the access tables never counts or
// writes it.
func replaceAccessFactors(ctx context.Context, tx *sql.Tx) (backup.MFARestore, error) {
	nowMs, err := storeNow(ctx, db.New(tx))
	if err != nil {
		return backup.MFARestore{}, err
	}

	if foreignErr := refuseForeignTOTPFactors(ctx, tx); foreignErr != nil {
		return backup.MFARestore{}, foreignErr
	}

	rec, err := readMFARestore(ctx, tx, nowMs)
	if err != nil {
		return backup.MFARestore{}, err
	}

	carried, err := carryTOTPLocks(ctx, tx)
	if err != nil {
		return backup.MFARestore{}, err
	}

	rec.Carried = backup.CarriedTOTPLocks{Factors: carried}

	cleared, err := clearRecoveryCodes(ctx, tx)
	if err != nil {
		return backup.MFARestore{}, err
	}

	rec.Cleared = backup.ClearedRecoveryCodes{Codes: cleared}

	return rec, nil
}

// keepRecoveryCodes copies the live recovery codes into the staged file, in
// tx. A swap that keeps the access tables keeps the principals of the live
// database, so each code keeps its person. A code whose person the staged
// file does not hold fails the foreign key, and the swap fails closed.
func keepRecoveryCodes(ctx context.Context, tx *sql.Tx) error {
	const keep = `INSERT INTO main.mfa_recovery_codes (person_id, digest)
SELECT person_id, digest FROM live.mfa_recovery_codes`

	if _, err := statementOf(keep).exec(ctx, tx); err != nil {
		return fmt.Errorf("keep recovery codes: %w", err)
	}

	return nil
}

// readMFARestore reads, before the carry, what a swap that replaces the
// access tables does to the second factors: the restored factors that lose
// the disable of their person, the live factors with a lock or a disable
// whose person has no factor in the staged file, and the live attempts of
// such a person. nowMs is the clock of the store.
func readMFARestore(ctx context.Context, tx *sql.Tx, nowMs int64) (backup.MFARestore, error) {
	const carriedDisables = `SELECT f.id, f.person_id FROM main.mfa_totp_factors f
WHERE f.disabled = 0 AND EXISTS (
    SELECT 1 FROM live.mfa_totp_factors l WHERE l.person_id = f.person_id AND l.disabled = 1)
ORDER BY f.id`

	const endedDisables = `SELECT l.id, l.person_id FROM live.mfa_totp_factors l
WHERE l.disabled = 1 AND NOT EXISTS (SELECT 1 FROM main.mfa_totp_factors f WHERE f.person_id = l.person_id)
ORDER BY l.id`

	const endedLocks = `SELECT COUNT(*) FROM live.mfa_totp_factors l
WHERE NOT EXISTS (SELECT 1 FROM main.mfa_totp_factors f WHERE f.person_id = l.person_id)
  AND (l.disabled = 1 OR l.locked_until_ms > ? OR l.sign_in_locked_until_ms > ?)`

	droppedAttempts := `SELECT COUNT(*) FROM live.mfa_totp_attempts t WHERE ` + stagedTOTPFactorOf("t") + ` IS NULL`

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

	if err := statementOf(endedLocks).queryRow(ctx, tx, nowMs, nowMs).Scan(&rec.Ended.Factors); err != nil {
		return backup.MFARestore{}, fmt.Errorf("count ended TOTP locks: %w", err)
	}

	if err := statementOf(droppedAttempts).queryRow(ctx, tx).Scan(&rec.Dropped.Attempts); err != nil {
		return backup.MFARestore{}, fmt.Errorf("count dropped TOTP attempts: %w", err)
	}

	return rec, nil
}

// factorPairsOf runs query in tx and returns the factor ID and the person ID
// of every row.
func factorPairsOf(ctx context.Context, tx *sql.Tx, query string) ([][2]string, error) {
	var out [][2]string

	if err := readFactorPairs(ctx, tx, query, &out); err != nil {
		return nil, err
	}

	return out, nil
}

// readFactorPairs runs query in tx and appends the factor ID and the person
// ID of every row to out. It returns the close error of the rows too.
func readFactorPairs(ctx context.Context, tx *sql.Tx, query string, out *[][2]string) (err error) {
	rows, queryErr := statementOf(query).query(ctx, tx)
	if queryErr != nil {
		return fmt.Errorf("read TOTP factors of the restore: %w", queryErr)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close TOTP factors of the restore: %w", closeErr))
		}
	}()

	for rows.Next() {
		var pair [2]string

		if scanErr := rows.Scan(&pair[0], &pair[1]); scanErr != nil {
			return fmt.Errorf("read TOTP factors of the restore: %w", scanErr)
		}

		*out = append(*out, pair)
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read TOTP factors of the restore: %w", rowsErr)
	}

	return nil
}

// refuseForeignTOTPFactors returns backup.ErrCorrupt, in tx, when the staged
// file holds a TOTP factor of a principal that is not a person, so that the
// swap rolls back. The calls that store a factor refuse such a principal, and
// a restore must not bring one in either. Defense in depth: the check of the
// column values of the backup reads one column and cannot see the kind of the
// principal; this check does not rely on it.
func refuseForeignTOTPFactors(ctx context.Context, tx *sql.Tx) error {
	var n int64

	err := statementOf(`SELECT COUNT(*) FROM main.mfa_totp_factors AS f
JOIN main.principals AS p ON p.id = f.person_id WHERE p.kind <> ?`).queryRow(ctx, tx, string(principal.KindPerson)).Scan(&n)
	if err != nil {
		return fmt.Errorf("count TOTP factors of other principals: %w", err)
	}

	if n > 0 {
		return fmt.Errorf("%d TOTP factors belong to a principal that is not a person: %w", n, backup.ErrCorrupt)
	}

	return nil
}

// carryTOTPLocks copies the live lock state of each person into each
// restored factor of the same person, in tx, and keeps the stricter value of
// each field: the higher failure counts and last step, the later lock ends,
// and the disable when either side holds it. The match is by person, not by
// factor ID: the live state of all factors of the person counts, so a lock
// carries over also when the factor IDs differ. A restore never makes a used
// step valid again and never ends a lock while the staged file holds a
// factor of the person. It returns the count of the restored factors that
// it changed.
func carryTOTPLocks(ctx context.Context, tx *sql.Tx) (int64, error) {
	const carry = `UPDATE main.mfa_totp_factors AS f SET
    failures = max(f.failures, l.failures),
    locked_until_ms = max(f.locked_until_ms, l.locked_until_ms),
    disabled = max(f.disabled, l.disabled),
    last_step = max(f.last_step, l.last_step),
    sign_in_failures = max(f.sign_in_failures, l.sign_in_failures),
    sign_in_locked_until_ms = max(f.sign_in_locked_until_ms, l.sign_in_locked_until_ms)
FROM (
    SELECT person_id, max(failures) AS failures, max(locked_until_ms) AS locked_until_ms,
        max(disabled) AS disabled, max(last_step) AS last_step, max(sign_in_failures) AS sign_in_failures,
        max(sign_in_locked_until_ms) AS sign_in_locked_until_ms
    FROM live.mfa_totp_factors GROUP BY person_id
) AS l
WHERE l.person_id = f.person_id AND (
    l.failures > f.failures OR l.locked_until_ms > f.locked_until_ms OR l.disabled > f.disabled
    OR l.last_step > f.last_step OR l.sign_in_failures > f.sign_in_failures
    OR l.sign_in_locked_until_ms > f.sign_in_locked_until_ms)`

	res, err := statementOf(carry).exec(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("carry TOTP locks: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count carried TOTP locks: %w", err)
	}

	return n, nil
}

// clearRecoveryCodes leaves the recovery codes of the staged file empty, in
// tx, and returns the count of the live codes that the swap removes. A backup
// carries no recovery code, so a code of an older backup never becomes valid
// again.
func clearRecoveryCodes(ctx context.Context, tx *sql.Tx) (int64, error) {
	var n int64

	if err := statementOf(`SELECT COUNT(*) FROM live.mfa_recovery_codes`).queryRow(ctx, tx).Scan(&n); err != nil {
		return 0, fmt.Errorf("count live recovery codes: %w", err)
	}

	// Defense in depth: the staged file loads only the tables of a backup,
	// and a backup carries no recovery code. This delete stays so that a
	// staged file that holds codes cannot make them valid. It does not rely
	// on the stage.
	if _, err := statementOf(`DELETE FROM main.mfa_recovery_codes`).exec(ctx, tx); err != nil {
		return 0, fmt.Errorf("clear staged recovery codes: %w", err)
	}

	return n, nil
}

// appendMFARestore appends the audit entries of rec in tx, which holds the
// staged file, after the copy of the control tables. It writes no entry for
// an empty count. The entries follow the chain state that the swap kept.
func appendMFARestore(ctx context.Context, tx *sql.Tx, rec backup.MFARestore) error {
	if rec.Empty() {
		return nil
	}

	q := db.New(tx)

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return err
	}

	entries := rec.Entries(codec.FromMillis(nowMs))

	for i := range entries {
		if _, err := appendAuditEntry(ctx, q, entries[i]); err != nil {
			return fmt.Errorf("append second-factor restore entry: %w", err)
		}
	}

	return nil
}
