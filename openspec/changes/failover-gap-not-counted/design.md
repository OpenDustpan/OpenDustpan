## Context

ADR 298 decision 11 says what a database gap must not do to durable operations and to the retention sweep. Main has the sentinel `namespace.ErrUnreachable` and the gap handling of renewals. The accounting of step errors and expiries, the one owner and the check of the sweep lock are missing.

## Decisions

1. **The runner decides, not each caller.** `Runner` itself defers `namespace.ErrUnreachable`. A new runner cannot forget it. `RunnerConfig.Deferred` stays for the errors that one runner adds. `durable.Permanent` wins over the gap rule.
2. **The store keeps each counted expiry.** A takeover writes one row with the owner and the expiry of the claim that it counts, in the transaction of the claim. A later check deletes the rows that a heartbeat refutes and lowers the count by the same number. A row can lower the count only one time.
3. **The check runs under the claim.** `RecheckExpiries` takes the claim, so only the holder changes the count.
4. **One owner.** The default settings of `NewServer` hold a random instance ID, and `WithInstanceID` ignores an empty ID, so the ID is never empty. The two functions that could give another owner go away. An empty owner fails the build of a runner (`durable.ErrInvalid`).
5. **The check comes with the lock.** `TryLockSweep` returns the check together with the release. A sweep cannot take a lock that it cannot check. The two are plain functions, as the release was before, so the SDK gets no new type.
6. **Backoff.** The heartbeat waits 1 second after the first failure, doubled up to a quarter of the lease, with jitter. The shipping keeps its bounds and takes a random time in the upper quarter of the wait, so the first wait after a failure stays longer than the ship interval.

## Structure

A store cannot implement the lock port without a check. The owner has no fallback function. The comparison of the heartbeat with the expiry is one SQL condition for each statement. No structure removes the need for the check before each batch, because PostgreSQL gives up an advisory lock with no message to the holder. A test that removes the check takes its place.

## Contract

Package `pkg/durable`:

```go
type Store interface {
	// ...
	// RecheckExpiries checks each counted expiry of the operation of c again,
	// takes back each one whose owner wrote a heartbeat after it, and returns
	// the count that stays. Errors: ErrClaimLost when c does not hold the
	// operation. It changes nothing on an error.
	RecheckExpiries(ctx context.Context, c Claim) (int, error)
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

Stored schema, the new table `durable_expiries`:

| Column | PostgreSQL | SQLite | Meaning |
| --- | --- | --- | --- |
| `operation_id` | `text NOT NULL`, references `durable_operations(id)` with `ON DELETE CASCADE` | `TEXT NOT NULL`, the same reference | the operation |
| `claim_token` | `bigint NOT NULL` | `INTEGER NOT NULL` | the fencing token of the claim that expired |
| `owner` | `text NOT NULL` | `TEXT NOT NULL` | the owner of that claim |
| `expired_at_ms` | `bigint NOT NULL` | `INTEGER NOT NULL` | the expiry in Unix milliseconds, on the database clock |

Primary key: `(operation_id, claim_token)`. No other index: the reads use the prefix `operation_id`.

## Risks

- A process that lives but hangs in a step gives no counted expiry, because its heartbeat goes on. The number of attempts shows it.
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
