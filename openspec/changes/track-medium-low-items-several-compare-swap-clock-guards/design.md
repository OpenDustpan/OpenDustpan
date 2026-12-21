## Context

Several instances share one database, and each has its own process clock. The spike `docs/spikes/multi-instance.md` found two gaps: M10, the save of the audit chain record without a comparison, and M23, the lease of a Pulumi update, the session and the sign-in request on the clock of the process.

## Decisions

1. **The port has no write of the chain record without a comparison.** `SwapChainRecord(ctx, old, next)` replaces `SaveChainRecord`. The statement is one `UPDATE` that compares every column. So a writer cannot forget the comparison.
2. **Two ways to use it.** `audit.UpdateChainRecord` reads, calls a function and swaps, and does it again after a loss. A change of one field uses it. A decision that also reads the log or the operations runs through `auditChain.decide`, which runs the complete decision again after a loss. Both stop after 10 losses with `ErrChainRecordChanged`, so a start fails closed.
3. **A migration keeps the marks of others.** The two writes of a migration keep `EnteredMaintenance` and `LogReplaced` of the record that they replace.
4. **The read that decides returns the clock.** `GetUpdate`, `GetSessionByDigest` and `TakeRequest` read the clock of the database in the statement that reads the row. The domain compares the expiry with that time. There is no second read and no other source: a failed statement gives no row and no time.
5. **The issue uses the same clock.** The start and the renewal of an update lease count from the time of the read that they decide on. The start of a session and of a sign-in request reads the database clock.
6. **Each text field of an entry has a limit in `Entry.Validate`.** Both stores call it before the transaction opens. A sum over the complete entry adds nothing to limits on each field.

## Structure

The bug class "a write of the record from an old read" goes away with the unconditional method. The bug class "an expiry on the process clock" goes away for a type when its check takes the time from the row and the service holds no clock for it.

## Contract

`pkg/audit`:

```go
type ChainRecordStore interface {
	ChainRecord(ctx context.Context) (ChainRecord, error)
	SwapChainRecord(ctx context.Context, old, next ChainRecord) error
}

func UpdateChainRecord(
	ctx context.Context, store ChainRecordStore, change func(rec ChainRecord) (ChainRecord, error),
) (ChainRecord, error)
```

`SwapChainRecord` returns `ErrChainRecordChanged` (the stored record is not `old`) and `ErrChainStateMissing` (no row). `ChainStore` embeds `ChainRecordStore`.

No table, route or CLI output changes.

## Layers (defense in depth)

| Layer | Guard | Test |
| --- | --- | --- |
| Store, chain record | The comparison in the statement of the write. | Eight writers from one record have one winner. A difference in each field alone refuses the write. |
| Server, chain record | A lost decision runs again from the new record. | A start that read "on" before another instance stored "off" keeps "off". |
| Server, chain record | The limit of the attempts. | A start whose writes all lose ends with an error and stores nothing. |
| Domain, entry | The byte limit of each text field. | A field one byte over its limit refuses the entry, and the head stays. |
| Domain, lease | The expiry against the time of the read. | A process clock one hour ahead or behind changes no answer. |
| Store, lease | Each write checks the lease digest and the status in its transaction. | On main: `pkg/store/storetest/updates.go`. |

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
| Stored console session: idle limit and maximum length | Process | Database |
| Stored sign-in request | Process | Database |
| Sealed console cookies, proof nonce | Process, ADR 297 decision 1 | No change |
| Proof of a runner | Process, ADR 133 decision 5: at most 60 seconds | No change |
| Temporary administrator of the host command | Process, ADR 245 decision 19: accepted | No change |
| Notification delivery lease | Process, ADR 298 decision 11: named in the guide | No change |
| Signed URL of a registry file | Process, 60 seconds of tolerance (ADR 426) | No change |
| Access token, job token, first administrator code | Process | Not in this change |
| Grant with an expiry | Process | Not in this change |
| Code of a password reset, passkey challenge, pending sign-in, TOTP lock, step-up challenge | Process | Not in this change |
| Link request of a forge account or a chat account | Process | Not in this change |
| Join token and handoff token of a runner | Process | Not in this change |
| Profile session, quota reservation, freeze window | Process | Not in this change |
| Lease of a workspace claim with no job, upload window of a state version | Process | Not in this change |

The rows "Not in this change" live for minutes to months. Skew moves their end by the skew and lets no second holder in, except for the lease of a workspace claim. They are a follow-up of #670.

## Risks

- Two instances that start again and again can use the 10 attempts of a start. The start then fails and names the cause.
- The clock of a new primary can differ after a failover. ADR 298 decision 11 gives the bound.
