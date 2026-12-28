---
version: 4
---

Issue: #670 (items M10 and M23). An earlier version of this proposal named #717, a closed issue about restores.

## Why

**Persona: operator.** An Operator runs two or more instances on one database. The clocks of the hosts can differ. The Operator needs one audit chain record that no instance overwrites by accident, and update leases that end at the same moment on each instance.

The user path:

1. **Server start.** Start two instances on one PostgreSQL database behind one load balancer. Both start with success, also when they start at the same time.
2. **CLI.** Run `pulumi up`. The lease of the update ends at the same moment on each instance, whatever the clock of the host says.
3. **Docs page.** Read `docs/guides/several-instances.md` for the rule of the clock.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Ten writes in a row of the chain record lose to other instances. | The start ends with `another instance changed the audit chain state`. | `opendustpan serve` again |
| The database does not answer. | 503 with `Retry-After: 5` in the shape of the API. | `curl /health/ready` |

## What Changes

- Each write of the audit chain record compares the stored record with the record that the writer read, in one statement. A start or a migration that loses reads again and decides again.
- Each text field of an audit entry has a byte limit.
- The lease of a Pulumi update gets its times from the database clock. The read that decides the expiry returns the time of the database in the same statement.

Out of scope:

- Stored console sessions and stored sign-in requests. ADR 297 replaces both on purpose with sealed cookies on the clock of the issuer. #5622 carries that build, and a comment on #670 says so (see the ADR check).
- The other expiry decisions. `design.md` lists each one with the clock that decides it.
- The other items of #670.
- Restore steps (`track-medium-low-items-several-durable-fenced-restore`).

## What main already does

These parts of the first version of this proposal need no change:

- **Two appends to one audit scope.** They never compete for a head. PostgreSQL holds the row of the namespace `FOR UPDATE`, or the advisory lock of `@server`, from the read of the last entry to the insert (`internal/store/postgres/audit.go:32 (func Store.Append)`, `:149 (func runServerAuditTx)`). The primary key is the namespace and the sequence. SQLite has one writer. The suite has the cases "concurrent appends keep the chain" and "batch concurrent writes" (`pkg/audit/audittest/chain.go:1406 (func testChainConcurrentAppends)`). A comparison with an expected head and a 409 would add a failure that the lock makes impossible. No client can send an entry: the audit routes only read.
- **The fence of an append.** `inControlFencedUpdateTx` checks it in the transaction of the append. The cases are "batch fence" and "a stale fence refuses a start entry".
- **A grant check in the append.** It must not exist. The server appends an entry also for a request that it refuses, and the subject of that entry has no grant. The check would drop the record of the refusal. Each route checks its action before the change, and the entry commits with the change.
- **The shared failure budget.** `AddFailure` reads the database clock in its one statement and counts each failure once (`internal/store/postgres/signin.go:19 (func Store.AddFailure)`). `pkg/store/storetest/signin_failures.go` is its suite. A successful sign-in calls no write of the counter.
- **503 with `Retry-After: 5` while the database does not answer.** The live spec `outage-503-shape` and its tests cover it. A read that returns the row and the time of the database fails as a whole, so no decision uses another clock.

## ADR check

**ADR 72: Scale out on one database with durable operations** (not owner-tagged). Decisions 2, 3 and 8 apply. Current rule: this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298.

- Quote (decision 2): "Each claimed operation has an expiry on the database clock."
- Quote (decision 8): "Each failed attempt writes once. A successful attempt writes nothing."
- Effect: the update lease follows the rule of the claim. The budget stays.
- Conflict: none.

**ADR 64: The audit chain is a start setting, and a change is a migration** (not owner-tagged). Decisions 4 to 7 apply. Current rule: this ADR, with ADR 72, 210.

- Quote (decision 5): "The server notes in `audit_chain_state` that a change waits, enters the maintenance mode of ADR 38, and changes nothing yet."
- Effect: the note, the marks and the state stay as they are. Only the write gets a comparison.
- Conflict: none.

**ADR 297: Console sessions are sealed cookies, not stored sessions** (the owner set the direction). Decisions 1, 2, 4 and 23 apply. Current rule: this ADR, with ADR 301, 333, 420.

- Quote (decision 1): "The issuer computes each deadline and each expiry from its own clock at the issue."
- Quote (title of decision 23): "No session in the database or a backup."
- Quote (status): "The state of a sign-in is in sealed cookies."
- Effect: #670 item M23 also names sessions and sign-in requests. ADR 297 is newer than the item and replaces both stored rows with sealed cookies on the clock of the issuer. A move of the rows to the database clock would go against the direction of the owner, and the fresh sign-in check, which reads the access cookie on the clock of the instance, would then compare two clocks. So this change leaves them out. #5622 carries the build of the cookies. Until then, the operator keeps the clocks of the instances in sync, and the guide says so.
- Conflict: none, because the two parts are out of scope.

**ADR 298: PostgreSQL failover readiness** (not owner-tagged). Decisions 4 and 11 apply. Current rule: this ADR, with ADR 337.

- Quote (decision 11): "The update lease of a Pulumi update and the lock of an OpenTofu workspace do not change."
- Effect: that decision is about the lease across a database gap. The length of the lease, its renewal and the lock after the expiry stay. Only the clock changes, as #670 item M23 asks.
- Quote (decision 11): "Notification delivery leases use the clock of the instance (`req.Now`). [...] This ADR does not change it."
- Effect: this change does not touch that lease.
- Conflict: none.

**ADR 133 and ADR 245** keep the clock of the process for the proof of a runner and for a temporary administrator of the host command. Quote (ADR 245 decision 19): "A clock skew between instances moves the expiry by the skew. The project accepts this." This change does not touch them. Conflict: none.

## Open questions

none

Questions considered and answered:

- Does the record need a version column? No. The statement compares every column. A record that changed and changed back is the record that the writer decided from.
- Can two instances with different `--audit-chain` settings still disagree? Yes. The setting of each process stays its own, and the readiness check `chain-gate` reports it. #670 item M14 covers the drift of settings.
- Does this change move every expiry to the database clock? No. It covers the lease that #670 item M23 names.
