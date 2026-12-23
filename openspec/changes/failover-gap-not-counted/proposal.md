---
version: 7
---

Issue: none. The project owner's agent asked for the missing part of ADR 298 decision 11.

Roadmap: milestone 7, high availability on one database (`docs/roadmap.md`).

## Why

**Persona: operator.** The operator runs two or more instances on one PostgreSQL database. The database fails over. A backup, a restore, a store check or a scheduled job that ran at that time must go on after the failover. It must not end failed because the database was away. An operation that crashes each process must still end failed.

The user path this change must make work:

1. **Database.** The operator promotes the standby. The instances lose the database for one or two minutes.
2. **API.** The operator reads the backup, the restore or the job after the failover. It runs or it succeeded. It did not end failed with the expiry limit or the attempt limit because of the gap.
3. **Docs.** The operator reads in the several-instances guide what a gap does to running work, and which clock skew the instances tolerate.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An operation ends failed with the expiry limit | Three holders stopped without an end write, and none of them wrote a heartbeat after its claim expired: the processes crashed | `journalctl -u opendustpan` on the instances that the log names |
| An operation ends failed with "durable operation step did not end" | The step, the count of 20, and that the process lived but the step did not end | `journalctl -u opendustpan` on the instance that ran the step |
| A retention sweep stops with "check the sweep lock" | The database closed the connection of the sweep lock. The next sweep continues the work | none: the next scheduled sweep runs |

Evidence for the claims above (main at 6726d8f8b):

- A step error is given back with no count only through the function `Deferred` of the runner. Proof: `Runner.runHeld` in `pkg/durable/runner.go`; the backup runner and the audit chain runner set `Deferred: nil`.
- Each takeover of a running operation counts an expiry, with no read of the heartbeats. Proof: `ClaimDurableOperation` in `internal/store/postgres/queries.sql` and `takeClaim` in `internal/store/sqlite/durable.go`; `rg -n durable_heartbeats internal/store/postgres/queries.sql` gives the three heartbeat queries only.
- One process can have several owners. Proof: `durableOwner` in `pkg/dustpan/schedules.go` made a new ID on each call, and `auditChainOwner` in `pkg/dustpan/auditchain.go` answered the constant `audit-chain`.
- The sweep never reads its lock connection again. Proof: `Sweeper.Sweep` in `pkg/inventory/sweep.go` got only a release function from `TryLockSweep`.

## What Changes

- Every runner gives an attempt back with no count when a step error wraps `namespace.ErrUnreachable`. A statement timeout and a full connection pool still count.
- The backup, restore and store check steps do not write a failed end because the database cannot be reached.
- The store does not count an expiry when the owner of the expired claim wrote a heartbeat after the expiry. The runner asks the store to check each counted expiry again before `ErrExpiryLimit` ends an operation.
- `NewServer` makes one random instance ID when the program gives none. Every runner, the heartbeat and the sink leases use it.
- The retention sweep checks its lock connection before each batch, and stops when the connection is dead.
- A backup or a restore that failed stays failed when the gap comes at its end write, also when only the answer of that write is lost.
- A step that returns late, after its lease ended, in 20 claims with no recorded step between them, while the process of each holder lives, ends its operation failed. The text names the step and the count, and the audit log gets one entry. The answers of a backup show the count.
- The heartbeat backs off with jitter after a failed write. The backoff of the audit sink shipping gets jitter.

Out of scope:

- The failover fault test with a real standby (ADR 298 decision 12).
- The lease of an audit sink. It has no expiry limit, so there is no count to correct.
- Notification delivery leases. ADR 298 decision 11 leaves them as they are. The guide names them.
- Jobs that a remote runner holds. The owner of such a claim writes no heartbeat of the server, so its expiries count as before.

## Usability

Where the path still costs the person time or surprises them:

- An expiry can count first and go away later. The operation then shows a lower number of expiries than before. The log has a line for it.
- An operation whose step returns late, in a process that lives, runs 20 times before it ends failed. With a lease of 30 seconds, this takes 10 minutes or more. The answer of a backup shows the count as `livingExpiryCount`.

- A step that never returns has no limit. The guide says what shows it and that a restart of the process ends it. For an operation that is no backup and no restore, nothing shows it while the renewals succeed.
- A restore that is stuck after its swap leaves maintenance mode, so the installation accepts writes on data that nothing checked. The guide gives the action.

## What main already does

- The claim loop backs off with jitter when a claim fails. (`Runner.Run` in `pkg/durable/runner.go`, `Backoff.Delay` in `pkg/durable/backoff.go`)
- The schedules back off with jitter when the store fails. (`Scheduler.loop` in `pkg/durable/scheduler.go`)
- The audit sink shipping doubles its wait after a failure, with no jitter. (`Shipper.loop` in `pkg/audit/ship.go`)
- A renewal that fails in a gap does not stop the step before the lease deadline. (`isGap` in `pkg/durable/runner.go`)
- The purge of a unit, the delete of its blobs and the finish of a blob purge record can run twice. The second purge answers `inventory.ErrNotFound`, and the sweep counts it as skipped.

## ADR check

- **ADR 298 decision 11** (not owner-tagged): "**A database gap does not count against the limits.**"; "An expiry does not count when the instance that held the claim wrote a heartbeat after the claim expired"; "The store checks this at the takeover, and again before `ErrExpiryLimit` ends an operation."; "`NewServer` sets one random instance ID at each start of the process when the embedder gives none."; "the sweep checks its lock connection with `SELECT 1` before each batch, and stops on an error."; "The claim loop, the schedules, the heartbeat and the audit sink shipping back off with jitter on `namespace.ErrUnavailable`." This change builds these lines. Changed by: ADR 337 changes decision 9 only. Current rule: this ADR, with ADR 337.
- **ADR 280 decision 3** (owner): "Each step of the restore checks the fencing token of the claim and can run again after a takeover." The change keeps the fence of each step. Changed by: ADR 281 extends decision 5; ADR 286 changes names; ADR 298 extends decision 4; ADR 302 extends. Current rule: this ADR, with ADR 281, 286, 298, 302.
- **ADR 280 decision 8** (owner): "The lease period of a durable operation stays fixed at 30 seconds." The change does not change the lease.
- **ADR 72** (one baseline before the first tag, durable operations): the change edits the baseline of each dialect and adds no numbered migration.

No conflict.

## Open questions

none

Questions considered and answered:

- What stops an operation whose step hangs in a process that lives? For a step that returns late, a second limit of 20 such expiries since the last recorded step (lead, 2026-12-22). A recorded step sets the count to 0. For a step that never returns, only a restart of the process.
- How does the store check an expiry a second time, when the claim that expired is gone? It keeps the owner and the expiry of each counted claim in the table `durable_expiries`. The column `durable_heartbeats.at_ms` alone cannot answer, because the operation row holds only the newest claim.
- Is a heartbeat at the exact time of the expiry a proof of life after it? No. ADR 298 says "after", so the comparison is strict.
- What does an operation do when the second check fails? The runner never ends it with `ErrExpiryLimit` on an unchecked count. A database that cannot be reached gives the attempt back. Any other error counts as a failure, so `MaxAttempts` bounds it.
- Does a restore of a backup keep the table? No. It is emptied, like the heartbeats that it is compared with. The count stays in the operation row, so an expiry from before the restore still counts.
- Does a permanent step error in a gap count? Yes. `durable.Permanent` says that the step already recorded its end.
- Which clock compares the heartbeat with the expiry? The clock of the database writes both, so a skew of an instance has no effect.
- Which bound does the clock of a new primary need? ADR 298 gives it: below 10 seconds. The guide gets it.
