# Design

## One source of the mark

RFC 151 stores "the live data did not pass its checks" in the restore row, in the swap transaction. The end of the checks, a new restore that passes, or a leave with the ID clears it. This change adds no second state. It reads this value in two places:

1. **The start of a backup**, in the transaction that inserts the row. If the restore of the mark still runs, the start fails.
2. **The export of an attempt**, in the snapshot that reads the tables.

`Summary` of `ExportPortable` returns the mark. So the mark and the data always come from one snapshot, and no caller can pass a mark. This structure removes the bug class "the mark does not belong to the data". The manifest and the row take the value from `Summary` only.

The start check alone is not enough. A start can commit right before the swap, and a late attempt can export after it. The export covers both, because it reads the mark with the data.

No attempt waits. ADR 280 decision 7 says that a backup never waits, and a purge waits for a running backup.

## Which attempt counts

`RecordBackupAttempt` stores the mark with the attempt, in the fenced transaction of the write step. An attempt that lost its claim stores nothing. When a second attempt runs the write step, its mark replaces the earlier one, also when the new mark is empty.

## The mark in a manifest is untrusted

A person who can write to the backup target can change the manifest. The server does these steps:

1. The reader accepts an empty value or a valid restore ID (`ParseRestoreID`). Any other value is `ErrCorrupt`.
2. The CLI checks the ID again before it prints it, because the text goes to a terminal.
3. No decision about rights, blobs or data depends on the value. A changed manifest can hide the mark. The row of the installation that made the backup still has it.

## Contract

### Go

```go
// pkg/backup
var ErrRestoreUnchecked = errors.New("a restore has not checked the live data yet")

// RestoreUncheckedError is an ErrRestoreUnchecked that names the restore.
type RestoreUncheckedError struct{ Restore RestoreID }

type Record struct {
	// ... as now
	UncheckedRestore RestoreID // empty: not marked
}

type Summary struct {
	// ... as now
	UncheckedRestore RestoreID
}

type Registry interface {
	// StartBackup and StartBackupClaimed also return *RestoreUncheckedError.
	RecordBackupAttempt(ctx context.Context, f durable.StepFence, id ID, attempt string, entries []audit.Entry, unchecked RestoreID) error
	// BlockingRestore returns the restore that refuses a start now.
	BlockingRestore(ctx context.Context) (RestoreID, bool, error)
}
```

Keep the audit entries and the fence rules of `pkg/backup/backup.go:623–637`. The two start signatures stay as in `pkg/backup/backup.go:596–606`. Both return `*RestoreUncheckedError` on a blocked start. Its `Error() string` describes the refusal and `Unwrap() error` returns `ErrRestoreUnchecked`. The new case in tasks.md:16 checks both with errors.As and errors.Is, the restore ID and absence of a new row on each store. `BlockingRestore` returns the zero ID, false and nil when clear. Propagate a failed read and refuse the start. The manifest case at tasks.md:12 requires `backup.ErrCorrupt` (pkg/backup/backup.go:527).

Existing store checks in pkg/store/storetest/backup.go cover `ErrAlreadyRunning` and `ErrAlreadyExists` at 2437,2447, `durable.ErrClaimLost`, `audit.ErrInvalidEntry` and `durable.ErrStepDone` at 2623–2635 and `ErrNotRunning` at 2829. Keep `durable.ErrInvalid` for invalid claims (pkg/store/storetest/backup_start_claimed.go:145), `durable.ErrCanceled` and `ErrNotFound` for canceled attempts and absent rows (pkg/backup/backup.go:627–631).

### API

| Route | Action | Change |
| --- | --- | --- |
| `POST /api/dustpan/v1/backups` | `server:backup` | 409 with `errorCode` `backup.restore-unchecked` and `errorArgs` `{"restore": "<ID>"}` |
| `GET /api/dustpan/v1/backups` | `server:backup` | Each entry gets `uncheckedRestore` (string, absent when not marked). The answer gets `blockedByRestore` (string, absent when a start is possible) |
| `GET /api/dustpan/v1/backups/{id}` | `server:backup` | `uncheckedRestore` as in the list. `manifest.uncheckedRestore` is the claim of the manifest |
| `GET /api/dustpan/v1/restores/{id}` | `server:restore` | `backupUncheckedRestore` (string, absent when the backup is not marked) |

No route changes its paging or gets an ETag. The answers name the ID of a restore to a holder of `server:backup`. The ID alone gives no access: each restore route needs `server:restore`.

### Schema

| Store | Table | Column |
| --- | --- | --- |
| SQLite | `backups` | `unchecked_restore TEXT NOT NULL DEFAULT '' CHECK (length(unchecked_restore) <= 64)` |
| PostgreSQL | `backups` | `unchecked_restore text DEFAULT ''::text NOT NULL`, with the check `length(unchecked_restore) <= 64` |

### CLI

`--wait-for-restore <duration>` has no default. The value is above 0 and at most 24 hours. Without the flag, a refused start fails at once.

The command sends one start. On `backup.restore-unchecked` it reads `GET /api/dustpan/v1/backups` every 10 seconds until `blockedByRestore` is absent. Then it sends one more start. A second refusal of the same kind goes on with the same limit. So the audit log gets one denied entry for each refused start, and none for a poll.

| Exit code | Meaning |
| --- | --- |
| 0 | The backup succeeded and has no mark |
| 1 | Any other failure, as now |
| 3 | The limit passed. The command started no backup |
| 4 | The backup succeeded and has the mark |

A restore whose checks failed gives exit code 4: the command makes the one backup, and the Job still shows a failure. A restore that failed after its checks passed gives 0, because the data is checked.

### Chart

`backup.schedule.waitForRestoreSeconds` (integer, default `3600`, `0` leaves the flag out). The template fails when the value is not less than `backup.schedule.activeDeadlineSeconds`. If Kubernetes stopped the Job first, exit code 3 would never show.

## Audit

A refused start writes one entry with the outcome denied. It has the caller, the action `server:backup`, the restore and the code. Today a refused start of a backup writes no entry: `rg -n audit internal/api/server/backups.go` gives no line. This change adds the entry for the new refusal only.
