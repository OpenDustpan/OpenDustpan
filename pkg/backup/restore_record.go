package backup

// Restore records of the online restore (ADR 38 decisions 8 and 9): one row
// for each restore the installation runs, with its state, the backup it
// restores, the backup taken before it, who asked, and the times.

import (
	"context"
	"errors"
	"time"
)

// Restore states.
const (
	// RestoreChecking runs the restore checks before it changes live data.
	RestoreChecking RestoreState = "checking"
	// RestoreApplying applies the staged data after the checks pass.
	RestoreApplying RestoreState = "applying"
	// RestoreSucceeded is a restore that replaced the live data.
	RestoreSucceeded RestoreState = "succeeded"
	// RestoreFailed is a restore that stopped early. Error names the cause.
	RestoreFailed RestoreState = "failed"
)

// RestoreID identifies one restore. IDs carry the prefix "rst-".
type RestoreID string

// String returns the ID as a plain string.
func (id RestoreID) String() string {
	return string(id)
}

// RestoreState is where a restore is in its run.
type RestoreState string

// String returns the state as a plain string.
func (s RestoreState) String() string {
	return string(s)
}

// RestoreRecord is one row of the restores table. BackupID is the backup the
// restore applies; PreBackupID is the backup of the live data taken before
// the apply, empty when the restore stopped before it. RequestedBy is the
// subject that asked. Error holds the failure text for an operator.
//
// DevReport is nil until RecordDevReport stores a report. The report holds the
// dev data that the restore removed, or, for a check-only restore, the dev
// data that it would remove, and the codes of the warnings that the answer
// carries. CreateRestore ignores it.
//
// CleanupDeferrals counts the cleanup tries that waited for a lock on the old
// data, and CleanupWait is the reason of the last wait. Both are zero until
// DeferRestoreCleanup counts a wait. CreateRestore ignores them.
type RestoreRecord struct {
	StartedAt   time.Time
	EndedAt     time.Time
	ID          RestoreID
	BackupID    ID
	PreBackupID ID
	RequestedBy string
	Error       string
	State       RestoreState
	DevReport   *DevStripReport
	// CleanupWait is the reason of the last cleanup wait, or empty.
	CleanupWait string
	// CleanupDeferrals is the number of cleanup tries that waited.
	CleanupDeferrals int
}

// Sentinel errors returned by the restore registry.
var (
	// ErrRestoreNotFound reports that a restore row does not exist.
	ErrRestoreNotFound = errors.New("restore not found")
	// ErrRestoreExists reports that a restore row with the same ID exists.
	ErrRestoreExists = errors.New("restore already exists")
	// ErrRestoreNotRunning reports that a restore is not running, so it
	// cannot finish.
	ErrRestoreNotRunning = errors.New("restore is not running")
	// ErrRestoreRunning reports a second restore started while one runs.
	// Only one restore runs at a time, across every instance on the
	// database.
	ErrRestoreRunning = errors.New("restore already running")
)

// Applier swaps the staged restore data into the live data in one step and
// fences it (ADR 38 decisions 6 and 7): a file rename plus a fence for
// SQLite, a schema swap plus a fence in one transaction for PostgreSQL. The
// staging area holds checked data from the stage step; the apply step moves it
// live and increments the failover version of every namespace, so leases,
// locks and update tokens from before the restore stop working even when the
// server crashes right after the swap.
type Applier interface {
	// ApplyStaging swaps the staged restore data into the live data, fences
	// every namespace, and removes the staging area. It reports ErrCorrupt
	// when no staged data exists.
	//
	// Before it changes anything, it reads the live installation kind from its
	// own database. When it cannot read the kind, it refuses the swap and
	// changes nothing. On a production installation it checks the whole
	// staging area, and refuses the swap with ErrDevBackupRefused when the
	// staging area holds a dev principal or a row that names one, whatever the
	// stage call, the manifest or the strip reported.
	ApplyStaging(ctx context.Context) error
}

// AccessKeepingApplier swaps staged data while it keeps the current access
// tables. A restore by a caller without server:restore-access uses it, so
// the access tables stay as they are and the other tables come from the
// backup, in the same step. It reports ErrRestoreAccessMismatch when the
// backup names access data that the kept tables do not hold, with no change.
type AccessKeepingApplier interface {
	// ApplyStagingKeepingAccess swaps the staged restore data into the live
	// data, keeps the current rows of the access tables, fences every
	// namespace, and removes the staging area. It reports ErrCorrupt when
	// no staged data exists. It makes the same dev data checks as ApplyStaging,
	// on the whole staging area, also on the access tables that it does not
	// take.
	//
	// temp_admins is an access table: the swap keeps the live rows of the
	// table and takes no staged row.
	ApplyStagingKeepingAccess(ctx context.Context) (KeepAccessResult, error)
}

// KeepAccessResult is what a swap that keeps the access tables changed beyond
// the plain swap.
type KeepAccessResult struct {
	// ExpiredUpdateLeases is the count of running updates whose lease the
	// swap expired. Those updates stay running and keep their stack locked
	// until an operator cancels them.
	ExpiredUpdateLeases int64
	// HeldUnits lists the IDs of the restored units with an open change hold, in
	// the order of the ID. It has at most MaxHeldUnits entries and one more: the
	// extra entry says that more units have a hold.
	HeldUnits []string
	// Jobs counts the jobs that the swap ended, because they had not ended in
	// the backup and could change real resources or the code in git.
	Jobs JobChanges
	// Runners is what the swap changed in the runners and the join tokens of
	// the backup.
	Runners RunnerChanges
}

// MaxHeldUnits bounds the held units that the result of a restore names.
const MaxHeldUnits = 500

// Fencer increments the failover version of every namespace, so writes
// that carry a fence from before the restore stop working. The version does
// not end a Pulumi update lease or a workspace lock: the swap transaction
// expires the lease of each running update, without ending the update, and
// releases each workspace lock.
type Fencer interface {
	// BumpFailoverVersions increments the failover version of every
	// namespace by one and returns the count of namespaces bumped.
	BumpFailoverVersions(ctx context.Context) (int64, error)
}
