package errcode

// RestoreBlobsMissing means that the data of a backup names blobs that the
// backup does not hold, so a restore of the backup would bring back rows with
// no content. The restore refuses the backup. The failure text of the restore
// carries the code in its row, for the operator.
const RestoreBlobsMissing = "restore.blobs-missing"

// RestoreLiveBlobsDamaged means that the backup before a restore found live
// blobs whose bytes do not match their records or do not open. A restore
// never writes over a live blob, so it stopped before any change of the live
// data. The failure text of the restore names the keys.
const RestoreLiveBlobsDamaged = "restore.live-blobs-damaged"

// RestoreLiveBlobsMissing means that the backup before a restore found more
// live blobs missing than the bound of the restore allows. The restore
// stopped before any change of the live data.
const RestoreLiveBlobsMissing = "restore.live-blobs-missing"

// RestorePreBackupForeign means that the backup before a restore is not one
// that the restore started. The restore stopped before any change of the
// live data.
const RestorePreBackupForeign = "restore.pre-backup-foreign"

// RestorePreBackupFailed means that the backup of the live data before a
// restore failed. The restore stopped before any change of the live data.
const RestorePreBackupFailed = "restore.pre-backup-failed"

// RestoreDataNotChecked means that a restore stopped after its swap, before
// the end of the check of the restored data. The restored data is live.
const RestoreDataNotChecked = "restore.data-not-checked"

// RestoreDataLive means that a restore stopped after the check of the restored
// data, before its last steps ended. The restored data is live and checked.
const RestoreDataLive = "restore.data-live"

// RestoreStuckStep means that a step of a restore did not end while the process
// that ran it lived.
const RestoreStuckStep = "restore.stuck-step"

// RestoreAlreadyRunning means that a start came while a restore runs. The
// answer names the running restore, which the server continues on its own.
const RestoreAlreadyRunning = "restore.already-running"

// RestoreSwapped means that a cancel came after the swap of the restore: the
// restored data is live, and the restore runs to its end.
const RestoreSwapped = "restore.swapped"

// RestoreEnded means that a cancel came after the end of the restore.
const RestoreEnded = "restore.ended"

// RestoreDataUnchecked means that the data of a restore is live and did not
// pass its checks. The installation stays in maintenance mode until another
// restore passes its checks or an operator leaves the mode.
const RestoreDataUnchecked = "restore.data-unchecked"

// argRestore is the name of the argument that carries a restore ID.
const argRestore = "restore"

// restoreSpecs are the codes of the restores of the installation.
func restoreSpecs() []Spec {
	return []Spec{
		{
			Code:    RestoreAlreadyRunning,
			Meaning: "another restore runs, so the start is refused; the answer names the running restore",
			Args:    []Arg{{Name: argRestore, Kind: KindIdentifier}},
		},
		{
			Code:    RestoreBlobsMissing,
			Meaning: "the data of the backup names blobs that the backup does not hold, so the restore refused it",
			Args:    nil,
		},
		{
			Code:    RestoreDataUnchecked,
			Meaning: "the restored data is live and did not pass its checks, so the installation stays in maintenance mode",
			Args:    nil,
		},
		{
			Code:    RestoreLiveBlobsDamaged,
			Meaning: "the backup before the restore found live blobs that are damaged, so the restore changed nothing",
			Args:    nil,
		},
		{
			Code:    RestoreLiveBlobsMissing,
			Meaning: "the backup before the restore found too many live blobs missing, so the restore changed nothing",
			Args:    nil,
		},
		{
			Code:    RestorePreBackupForeign,
			Meaning: "the backup before the restore is not one that the restore started, so it changed nothing",
			Args:    nil,
		},
		{
			Code:    RestorePreBackupFailed,
			Meaning: "the backup of the live data before the restore failed, so the restore changed nothing",
			Args:    nil,
		},
		{
			Code:    RestoreDataNotChecked,
			Meaning: "a step of the restore did not end after the swap, so the restored data is live and not checked",
			Args:    nil,
		},
		{
			Code:    RestoreDataLive,
			Meaning: "the restored data is live and checked, but the last steps of the restore did not end",
			Args:    nil,
		},
		{
			Code:    RestoreStuckStep,
			Meaning: "a step of the restore did not end while its process lived, so the server ended the restore",
			Args:    nil,
		},
		{
			Code:    RestoreSwapped,
			Meaning: "the restore already swapped the data, so a cancel cannot stop it",
			Args:    []Arg{{Name: argRestore, Kind: KindIdentifier}},
		},
		{
			Code:    RestoreEnded,
			Meaning: "the restore already ended, so a cancel has nothing to stop",
			Args:    []Arg{{Name: argRestore, Kind: KindIdentifier}},
		},
	}
}
