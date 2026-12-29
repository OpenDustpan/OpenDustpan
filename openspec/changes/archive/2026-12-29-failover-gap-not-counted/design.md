## Context

ADR 298 decision 11 says what a database gap must not do to durable operations and to the retention sweep. Main has the sentinel `namespace.ErrUnreachable` and the gap handling of renewals. The accounting of step errors and expiries, the one owner and the check of the sweep lock are missing.

## Decisions

1. **The runner decides, not each caller.** `Runner` itself defers `namespace.ErrUnreachable`. A new runner cannot forget it. `RunnerConfig.Deferred` stays for the errors that one runner adds. `durable.Permanent` wins over the gap rule.
2. **The store keeps each counted expiry.** A takeover writes one row with the owner and the expiry of the claim that it counts, in the transaction of the claim. A later check deletes the rows that a heartbeat refutes and lowers the count by the same number. A row can lower the count only one time.
3. **The check runs under the claim.** `RecheckExpiries` takes the claim, so only the holder changes the count.
4. **One owner.** The default settings of `NewServer` hold a random instance ID, and `WithInstanceID` ignores an empty ID, so the ID is never empty. The two functions that could give another owner go away. The server gives this ID to every service. An empty owner fails the build of a runner (`durable.ErrInvalid`). The services of the backup, the restore and the store check keep a fixed name for a caller that gives no owner (`backup`, `restore`, `store-check`). No heartbeat has such a name, so each expiry then counts.
5. **The check comes with the lock.** `TryLockSweep` returns the check together with the release. A sweep cannot take a lock that it cannot check. The two are plain functions, as the release was before, so the SDK gets no new type.
6. **Backoff.** The heartbeat waits 1 second after the first failure, doubled up to a quarter of the lease, with jitter. The shipping keeps its bounds and takes a random time in the upper quarter of the wait, so the first wait after a failure stays longer than the ship interval.
7. **A failed end is one write.** `RestoreEnd` carries the audit entries, and `FinishRestore` appends them in the transaction of the end. No step of the restore is marked as done before the end is stored. The staging areas go after the end.
8. **A failed end records its own step name.** The end write of a failed backup or restore records `durable.StepFailed`. When the answer of the write is lost, the runner of the next claim finds that record before it runs a step, and ends the operation failed. An older binary does not know the name and also ends the operation failed (`ErrUnknownStep`).
9. **A full database is no gap.** The code of the server in a failed connect gives the class, so a refusal because of the connection limit (53300) counts. The statement deadline in the wait for a pool connection counts too, when all connections of the pool are in use and the pool gave none to the call.
10. **A dead session is a gap.** The functions of a long transaction return their own sentinel with no driver error. `inLongTx` marks the error as a gap when the session of the transaction ended because the server stops, or with no code of the server. The connection keeps the SQLSTATE of the error that ended its session. A session that the server ended at the bound of an idle transaction (25P03) or of a transaction (25P04) is no gap.
11. **The lock connection has the statement deadline.** The statements on the connection of the sweep lock run through the guarded wrapper.
12. **A stuck step has a limit of 20 (lead, 2026-12-22).** A takeover of an operation whose holder wrote a heartbeat after the expiry adds 1 to `living_expiries`, in the transaction of the claim. The write that records a step sets it to 0. The record of `StepFailed` ends no step, so the count stays from it on, and the answer of a failed backup shows it. The expiry of a holder that stopped does not change it. The second check adds an expiry that it takes back only when the claim expired after the last recorded step. At 20, the runner does not run the step. It runs the function `EndStuck` of the kind, which ends the row of the domain, and ends the operation failed. The limit has no setting.
13. **The end of a stuck step and its audit entry are one write.** The runner knows no audit log, so the port `durable.Store` gets the method `FailStuck`.
14. **A stuck restore takes the path of every failed restore.** After the swap and before the end of the after-apply step, its cause is `ErrRestoreDataNotChecked` with the code `restore.data-not-checked`. The row keeps the state `failed` that this path writes now. A change of the end state of this path applies to a stuck restore too. After the end of the after-apply step, the cause is `ErrRestoredDataLive` with the code `restore.data-live`. The sweep of the restores with no end write uses the same two texts and codes (`StoppedRestoreEnd`). The end entry of the restore holds the step.
15. **The export bounds each write to the target.** The server ends an idle transaction after 15 minutes, but the export waits for the target and does not see it. While the server still sends rows, no bound of the server applies. The store aborts a file whose write takes longer than the idle bound, and the abort cancels the `Put`. The backup ends failed after one attempt.
16. **A slow end write is a counted failure.** The end of a failed restore that meets a statement timeout or a full server is written again at the next attempt. At the last attempt the server writes the end without its audit entries, as it does for an entry that the store refuses.

## Structure

A store cannot implement the lock port without a check. The owner has no fallback function. The comparison of the heartbeat with the expiry is one SQL condition for each statement. No structure removes the need for the check before each batch, because PostgreSQL gives up an advisory lock with no message to the holder. A test that removes the check takes its place.

## Contract

Package `pkg/durable`:

```go
// StepFailed is the step name that a domain write records when it ends the
// work of an operation failed. NewRunner refuses a kind with this step name.
const StepFailed = "failed"

// ErrFailureRecorded is the error of an operation that recorded StepFailed.
var ErrFailureRecorded error

type Store interface {
	// ...
	// RecheckExpiries checks each counted expiry of the operation of c again,
	// takes back each one whose owner wrote a heartbeat after it, and returns
	// the count that stays. Errors: ErrClaimLost when c does not hold the
	// operation. It changes nothing on an error.
	// It adds each expiry after the last recorded step to LivingExpiries.
	RecheckExpiries(ctx context.Context, c Claim) (ExpiryCounts, error)
	// FailStuck ends the operation of c failed with the text of stuck, and
	// appends one audit entry in the same transaction. Errors: ErrClaimLost,
	// and ErrInvalid for a stuck with no step or no count. A requested cancel
	// ends the operation canceled, with no entry.
	FailStuck(ctx context.Context, c Claim, stuck StuckStepError) error
}

// StuckStepLimit is the limit of Operation.LivingExpiries.
const StuckStepLimit = 20

type StuckStepError struct {
	Step     string
	Expiries int
}

type ExpiryCounts struct{ Expiries, Living int }

type KindSpec struct {
	// ...
	// EndStuck ends the row of the domain in place of a stuck step, or nil.
	EndStuck func(ctx context.Context, sc StepContext, cause error) error
}

// RandomDelay returns Delay(attempt) with a jitter from crypto/rand.
func (b Backoff) RandomDelay(attempt int) time.Duration
```

`Claim` of the same port: a takeover adds 1 to `Operation.Expiries`, except when the owner of the expired claim wrote a heartbeat after its expiry.

Package `pkg/inventory`:

```go
type SweepLocker interface {
	// Errors: ErrSweepRunning when another sweep holds the lock. An error of
	// check wraps namespace.ErrUnreachable when the database cannot be reached.
	TryLockSweep(ctx context.Context) (check func(ctx context.Context) error, release func(), err error)
}
```

Package `pkg/backup`:

```go
type RestoreEnd struct {
	// ...
	// Audit holds the entries that the end appends, in order, to the audit log
	// of the installation, in the transaction of the end.
	Audit []audit.Entry
}
```

`RegistryReader.GetBackupStatus` returns `durable.ExpiryCounts` in place of the count of the expiries.

`FinishRestore` returns the error of an audit entry that is not valid, and then changes nothing.

Stored schema, the new table `durable_expiries`:

| Column | PostgreSQL | SQLite | Meaning |
| --- | --- | --- | --- |
| `operation_id` | `text NOT NULL`, references `durable_operations(id)` with `ON DELETE CASCADE` | `TEXT NOT NULL`, the same reference | the operation |
| `claim_token` | `bigint NOT NULL` | `INTEGER NOT NULL` | the fencing token of the claim that expired |
| `owner` | `text NOT NULL` | `TEXT NOT NULL` | the owner of that claim |
| `expired_at_ms` | `bigint NOT NULL` | `INTEGER NOT NULL` | the expiry in Unix milliseconds, on the database clock |

Table `durable_operations` gets the column `living_expiries` (`bigint` and `INTEGER`, `NOT NULL DEFAULT 0`).

The answers of `GET /api/dustpan/v1/backups/{id}` and of its check get the field `livingExpiryCount` next to `expiryCount`.

Primary key of `durable_expiries`: `(operation_id, claim_token)`. No other index: the reads use the prefix `operation_id`.

## Risks

- A step that ignores its canceled context holds its runner for ever. The process never takes the operation again, so the count cannot reach 20. The server does not abandon the goroutine.
- A step that hangs while its renewals succeed has no expiry, so no limit applies.
- A statement that makes the database restart ends the attempt with a gap each time, so its operation runs again without a limit.
- A restore that is stuck after its swap leaves maintenance mode on data that nothing checked.
- A connection that closes before the client reads the code of the server is a gap, also when the server ended the session at a bound.
- A step that needs more than 20 claims, because it never renews and each run starts again, ends its operation failed.
- A process that stops between the end of the domain row and `FailStuck` ends the operation with `ErrFailureRecorded` and with no entry of the stuck step. The row holds the text.
- In a gap in which the connections stop answering and do not close, all connections of a pool can be in use. A step that waits for the pool then counts a failure.
- The end entry of a store check follows its commit. A lost answer loses the entry. The row keeps the result.
- The swap counts its try before it swaps. A gap in the swap uses one of the 3 tries.
- The clock of a new primary can be behind the clock of the old one. A heartbeat then looks older than it is, and the gap counts. This fails safe.
- A sweep that loses its lock can finish the batch that it started. Each delete of a batch can run twice.

## Diagrams

```mermaid
sequenceDiagram
participant A as Instance A
participant DB as Database
participant B as Instance B
A->>DB: claim, token 1
Note over A,DB: gap longer than the lease
A->>DB: heartbeat after the expiry
B->>DB: takeover, token 2
DB-->>B: expiries stay 0
```
