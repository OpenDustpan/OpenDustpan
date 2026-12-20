---
version: 1
---

Issue: #2283.

## Why

**Persona: operator.** An operator runs `opendustpan restore` on a large installation. The swap step of the restore copies the durable control tables of the live data into the restored data, under a lock of those tables. The claim renewal of the restore writes to the same table and waits for that lock. On SQLite, the renewal waits for the whole swap. When the swap is slow, the renewal does not finish before the lease ends. The worker log shows `durable operation claim renewal failed`, the swap rolls back, and a worker runs the swap again from its start. Each new try takes the same time, so a slow swap can roll back again and again, and the restore never ends.

The operator reads the state with `GET /api/dustpan/v1/restores/{id}`. Today the restore stays `applying` with no limit, and the guide does not say what a lost claim looks like.

## What Changes

- The swap copies the durable operations and their steps in two passes. The first pass copies all their rows before the lock (on PostgreSQL, before `LOCK TABLE`; on SQLite, before the store write lock). A renewal does not wait for it. The second pass, under the lock, deletes each row of the restored data that no live row equals in all columns, and inserts each live row whose key the restored data does not hold. So the work under the lock does not grow with the count of durable operations and steps that did not change.
- Each try of the swap step counts one try on the restore row (`swap_tries`) under the fence of the step, before it swaps. A swap that commits records its step, so each earlier try rolled back. When 3 tries rolled back (the limit of the holders of a durable operation that stop with no end write, `durable.DefaultExpiryLimit`), the restore ends `failed` with the error `restore swap rolled back 3 times; the live data did not change; see the restore guide`. The audit log gets an entry at the first rollback and at the limit.
- The restore guide says what an operator sees when the restore loses its claim, and what the limit does.

Out of scope: a longer lease for the swap (ADR 280 decision 8 fixes the lease at 30 seconds), and retention of the rows of `durable_operations` and `durable_steps` (it deletes records, so it needs an RFC and the owner).

Upgrade path: none. No tag shipped the `restores` table, so the baseline of each dialect gets the column `swap_tries` in place.

## ADR check

- ADR 280 decision 8 (owner): "The lease period of a durable operation stays fixed at 30 seconds. No flag and no setting changes it." The change keeps the lease. The two-pass copy shortens the time that a renewal waits; it does not change the lease.
- ADR 280 is extended by ADR 281, 286, 298 and 302 (`docs/adr/INDEX.md`, row 280). None of them changes decision 8.
- ADR 322 (no migrations before the first tag): the column goes into the baseline of each dialect in place.
- The decision on #2283 (owner choice recorded on the issue): a bound on rolled-back swaps that ends the restore failed with an audited reason, with the existing limit of 3, and a two-pass copy. No ADR conflict.

## Open questions

none

Questions considered:

- Which limit? The decision on the issue says to reuse the existing limit of 3: `durable.DefaultExpiryLimit` in `pkg/durable/runner.go`.
- Does a swap that fails for another reason count? Yes. The step cannot tell a rollback by a lost claim from other rollbacks after the fact, and each one changed no live data. The durable runner keeps its own limits as before.
- Does the count show in the API? No. The error text of the failed restore, the audit entries and the worker log name the count and the limit. The constant is a code constant and not a default that a setting changes.
