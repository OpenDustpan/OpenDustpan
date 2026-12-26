## Context

Several instances share one database, and each has its own process clock. The spike `docs/spikes/multi-instance.md` found two gaps: M10, the save of the audit chain record without a comparison, and M23, the lease of a Pulumi update, the session and the sign-in request on the clock of the process.

## Decisions

1. **The port has no write of the chain record without a comparison.** `SwapChainRecord(ctx, old, next)` replaces `SaveChainRecord`. The statement is one `UPDATE` that compares every column. So a writer cannot forget the comparison.
2. **Two ways to use it.** `audit.UpdateChainRecord` reads, calls a function and swaps, and does it again after a loss. A change of one field uses it. A decision that also reads the log or the operations runs through `auditChain.decide`, which runs the complete decision again after a loss. Both stop after 10 losses with `ErrChainRecordChanged`, so a start fails closed.
3. **A migration keeps the marks of others.** The two writes of a migration keep `EnteredMaintenance` and `LogReplaced` of the record that they replace.
4. **A migration never replaces a later change.** The approval puts two things into the input of the durable operation: the change, and the change that the record held at the approval. So the start of a run never comes from a read of the worker. Before each scope and at each write of the record, the record must hold one of these two. Else a later approved change came, and the migration ends with `ErrChainRecordChanged`, with no retry.
   The record holds the time of the approved change in `migrating_at` from the approval to the last write of the migration, for a change to `on` and to `off`. So a run writes only while its own wait is in the record. A record of its own change with no such time means that the change ended. A wait with no time or with another time is the wait of an instance that asks for another change. The run then writes nothing. After it, the server leaves maintenance mode only while no change waits.
   **An approval and a withdrawal have one winner.** An instance withdraws a wait when its setting is the stored state. The approval compares the record with the record that the person decided from, writes `migrating_at`, starts the operation and adds the entry, all in one transaction. So a withdrawal that read the record before the approval loses its write. It then logs no withdrawal and does not leave maintenance mode. An approval after a withdrawal gets `ErrNoChainChange` and starts nothing. On PostgreSQL the approval locks the row of the record first, so a withdrawal at the same time waits for it. The rule is `audit.ApproveWait`, and the two stores use it.
   An operation from before this change has no such time in the record. It fails after one run, the change still waits, and a person approves it again.
5. **A clear of the maintenance note keeps a wait.** The decision comes from the record that is stored at the write. A record that waits keeps its note.
6. **The swap of a restore and a write of the record never overlap (PostgreSQL).** The swap copies the record into the restored schema. So a write takes the swap lock in shared form first, as a snapshot read does. It commits before the copy, or it waits for the end of the swap and then compares with the record of the restored schema. SQLite has the lock of the store.
7. **The read that decides returns the clock.** `GetUpdate` reads the clock of the database in the statement that reads the row. The domain compares the expiry with that time. There is no second read and no other source: a failed statement gives no row and no time.
8. **The issue uses the same clock.** The start and the renewal of an update lease count from the time of the read that they decide on.
9. **Each text field of an entry has a limit in `Entry.Validate`.** Both stores call it before the transaction opens. These limits bound one field. They do not bound the memory of an entry: an entry can hold 256 changes, each with a value of 1 MiB, which is more than 256 MiB. This change adds no limit for the complete entry.

## Structure

The bug class "a write of the record from an old read" goes away with the unconditional method. The bug class "an expiry on the process clock" goes away for a type when its check takes the time from the row and the service holds no clock for it.

## Contract

`pkg/audit`:

```go
func ApproveWait(rec ChainRecord, started ChainChange, at time.Time) (ChainRecord, error)

type ChainStore interface {
	ChainRecord(ctx context.Context) (ChainRecord, error)
	SwapChainRecord(ctx context.Context, old, next ChainRecord) error
	// StartChain, EndChain and LastEntry do not change.
}

func UpdateChainRecord(
	ctx context.Context, store ChainStore, change func(rec ChainRecord) (ChainRecord, error),
) (ChainRecord, error)
```

`SwapChainRecord` returns `ErrChainRecordChanged` (the stored record is not `old`) and `ErrChainStateMissing` (no row).

`ApproveChainChange` of the approval port in `pkg/dustpan` gets the parameter `started audit.ChainChange`. It returns `ErrNoChainChange` (no change waits) and `ErrChainRecordChanged` (another change ended after `started`). The API answers 409 for both.

No table, route or CLI output changes.

## Layers (defense in depth)

| Layer | Guard | Test |
| --- | --- | --- |
| Store, chain record | The comparison in the statement of the write. | Eight writers from one record have one winner. A difference in each field alone refuses the write. |
| Server, chain record | A lost decision runs again from the new record. | A start that read "on" before another instance stored "off" keeps "off". |
| Server, chain record | A clear of the note keeps a wait of another instance. | The other instance sets the wait before the clear writes. The wait and the note stay. |
| Domain, chain record | A migration writes only over its own running change or the change of the approval. | A worker stops before its first read, between two scopes or before its last write, and a later change ends. The later change stays, and no scope gets an entry. |
| Domain, chain record | A run of an ended change writes nothing. | An instance waits for another change. The wait stays, for a change to `on` and to `off`. |
| Store, chain record | The approval writes its time over the record that the person decided from. | An approval and a withdrawal in both orders and at the same time have one winner. Only a winning approval has an entry and an operation. |
| Domain, chain record | A migration writes only while the wait of its approval is in the record. | An instance withdraws the wait before each call of the worker, with and without a new wait after it. The record stays. |
| Server, chain record | A withdrawal that lost decides again. | A person approves between the read and the write of a start. The log names no withdrawal, and maintenance mode stays until the migration ends. |
| Server, chain record | A migration that lost does not run again. | A later change ends before the claim. The step runs one time, and the operation fails. |
| Server, chain record | Maintenance mode stays while a change waits. | Another instance waits when a migration ends. Maintenance mode stays. |
| Store, chain record | The swap lock in shared form (PostgreSQL). | A write during the swap of a restore is in the record after the swap, or it is refused. |
| Server, chain record | The limit of the attempts. | A start whose writes all lose ends with an error and stores nothing. |
| Domain, entry | The byte limit of each text field. | A field one byte over its limit refuses the entry, and the head stays. |
| Domain, lease | The expiry against the time of the read. | A process clock one hour ahead or behind changes no answer. |
| Store, lease | Each write checks the lease digest and the status in its transaction. | On main: `pkg/store/storetest/updates.go`. |

One window of a stale migration worker stays (#5769). The check of the record and the marker entry of one scope are two transactions. A worker that stops between the two, for longer than its claim, can write a start or an end entry in that one scope after a later change ended. It does not change the record. The effect, measured on SQLite and PostgreSQL:

- **An end entry while the state is `on`.** The chain check of the scope fails. Later entries of the scope have no hash. An approved change to `off` makes the check pass, and an approved change to `on` after it gives new entries a hash again.
- **A start entry while the state is `off`.** The chain check of the scope fails. An approved change to `on` makes it pass, and a change to `off` after it goes back to the setting.
- **A restart repairs neither.** The setting is the stored state, so no change waits.

The durable operation ends the context of a worker before its claim expires, so the process must stop to reach this. A complete fix checks the claim of the operation in the transaction of each marker entry.

A lost swap is not a refusal of a caller, so it writes no denied entry. The start logs its error.

## Each expiry decision and its clock

"Database" means that the decision reads the clock of the database. "Process" means the clock of the instance that serves the request.

| Decision | Clock on main | This change |
| --- | --- | --- |
| Claim of a durable operation, schedule, worker heartbeat | Database | No change |
| Audit sink lease, blob delete lease | Database | No change |
| Runner claim, job claim | Database | No change |
| Sign-in failure window, lock of a sign-in name | Database | No change |
| Deadline of a blob write attempt, sweeps of blobs | Database | No change |
| Inactivity disable of tokens and accounts | Database | No change |
| Lease of a Pulumi update | Process | Database |
| Stored console session: idle limit and maximum length | Process | No change: ADR 297 replaces it, build in #5622 |
| Stored sign-in request | Process | No change: ADR 297 replaces it, build in #5622 |
| Sealed console cookies and their nonce | Process, ADR 297 decisions 1 and 7. No route of main uses them yet | No change |
| Time of a runner proof | Process, ADR 133 decision 5: at most 60 seconds | No change |
| Nonce of a runner proof | Process: the instance that deletes old nonces decides | No change: #5648 |
| Temporary administrator of the host command | Process, ADR 245 decision 19: accepted | No change |
| Notification delivery lease | Process, ADR 298 decision 11: named in the guide | No change |
| Signed URL of a registry file | Process, 60 seconds of tolerance (ADR 426) | No change |
| Job token | Mixed: the end of the claim lease comes from the database, and the instance compares it with its own clock (`pkg/jobtoken/service.go`) | Not in this change |
| Access token, first administrator code | Process | Not in this change |
| Grant with an expiry | Process | Not in this change |
| Break-glass pass of a gate | Process | Not in this change |
| Code of a password reset, passkey challenge, pending sign-in, TOTP lock, step-up challenge | Process | Not in this change |
| Used CAS ticket | Process | Not in this change |
| Link request of a forge account or a chat account | Process | Not in this change |
| Join token and handoff token of a runner, age of a runner key | Process | Not in this change |
| Session key ring: first seal, retirement and period of a version | Process | Not in this change |
| Profile session, quota reservation, freeze window | Process | Not in this change |
| Lease of a workspace claim with no job | Process | Not in this change: #5647 |
| Upload window of a state version | Process | Not in this change |

The end of the overlap of a trust bundle comes from the clock of the instance too, but no decision on main reads it: the API only shows it.

The effect of a difference between the clocks on the rows "Not in this change":

- **Most rows** live for minutes to months. The difference moves their end by itself, earlier on a fast instance and later on a slow one. No second holder gets in.
- **Lease of a workspace claim with no job.** This row can let a second holder in. A renewal is due each 30 seconds and the lease is 90 seconds. The sweep of a fast instance ends a live claim from 60 seconds of difference, and from 30 seconds after one missed renewal. Another run can then get the claim.
- **Nonce of a runner proof.** Up to 60 seconds of difference each instance refuses a replay. Above that, a fast instance can delete a nonce while a slow one still accepts the proof, so a replay can pass.
- **Job token.** An instance whose clock is ahead by more than the rest of the lease refuses the token of a job that runs. With the lease of 90 seconds this starts at 60 seconds, and at 30 seconds after one missed renewal. An instance that is behind accepts the token after the end of the lease, until another claim takes the operation: the claim token then ends the old token on each instance.
- **Break-glass pass.** The window of 15 minutes moves by the difference. The store marks a pass as used in the transaction of the use, so it lets only one write through.
- **Used CAS ticket.** The record stays for one hour. A fast instance can delete it early only when the difference is near one hour. The CAS server refuses a used ticket too.
- **Age of a runner key.** The limit of 30 days moves by the difference.
- **Session key ring.** A new version waits 5 minutes before its first seal, and each instance reads the ring each minute. An instance that is ahead by more than about 4 minutes can seal with a version that another instance does not hold yet. That instance reads the ring again when it gets the unknown key ID.

They are a follow-up of #670.

## Risks

- Two instances that start again and again can use the 10 attempts of a start. The start then fails and names the cause.
- The clock of a new primary can differ after a failover. ADR 298 decision 11 gives the bound.
