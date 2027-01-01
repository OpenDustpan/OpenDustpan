# Tasks

Each SECURITY task shows a test that fails when the guard is removed.

## 0. Before the code

- [x] 0.1 Record the owner decision in ADR 490.
- [ ] 0.2 SECURITY. Make both loss cases in the reproduction executable. Verify production exports with an online and offline original, delayed listings, an upload in progress and a restore. Exercise SQLite, PostgreSQL, a directory and an S3-compatible store.
- [ ] 0.3 SECURITY. Enforce independent storage authority. Test single and batch delete, overwrite, lifecycle policy, purge, expiry, rollback and retry after a new backup pin. Test a read-only clone and a writable HA pair. Document the contract for embedders. Removal test: `TestStorageAuthorityGuard` sends a clone without write authority directly to the check and fails without it. `TestStorageAuthorityDenied` reads the denied audit entry for the refused operation.
- [ ] 0.4 SECURITY. Verify fencing before takeover, refusal of stale evidence and denial to the former writer. Check pending count, bytes, oldest age, capacity and retention warnings. Test the separate backup target. Removal test: `TestTakeoverEvidenceGuard` sends stale fencing evidence directly to the check and fails without it. `TestTakeoverEvidenceDenied` reads the denied audit entry for the refused operation.

## 1. The rule

- [ ] 1.1 The port for the owner tables, its conformance suite, then the SQLite and PostgreSQL adapters and the tables in both baselines. The writes work in maintenance mode. Test: a backup leaves the rows out, a restore keeps them.
- [ ] 1.2 The change of the token: a crash after each step, two replicas at the same time, a late put, a deleted marker that the store still lists.
- [ ] 1.3 SECURITY. The check. Test: `TestCheckErrorsRefuse`, `TestHostileMarkerNames`. Removal test: `TestOwnerMarkerGuard` sends a foreign marker directly to the check and fails without it. `TestOwnerMarkerDenied` reads the denied audit entry for the refused operation.
- [ ] 1.4 SECURITY. The wait of a process. Test: `TestFreshCopyWaits`, `TestWaitRestarts`. Removal test: `TestOwnerWaitGuard` sends a delete before the wait ends directly to the check and fails without it. `TestOwnerWaitDenied` reads the denied audit entry for the refused operation.
- [ ] 1.5 SECURITY. The stop. Test: `TestOldCopyStops`, `TestBothStop`, `TestStopCrash`. Removal test: `TestOwnerStopGuard` sends a delete after a stop directly to the check and fails without it. `TestOwnerStopDenied` reads the denied audit entry for the refused operation.
- [ ] 1.6 The original is off, somebody copies the database, the copy runs, the original starts again. The original deletes nothing and the copy stops.
- [ ] 1.7 A test with random steps of two databases with two processes each, with crashes, pauses and late listings: no unsafe delete with the original on, and no stop with one database.
- [ ] 1.8 The wait goes on while a put fails, and the older marker stays until the new one is confirmed.

## 2. The callers and the wiring

- [ ] 2.1 Each caller of the design table handles a refused delete, with one test for each row.
- [ ] 2.2 SECURITY. The checked store and the type of the raw store in `NewServer`. Test: `TestOwnedDeleteRefuses`. A database adapter without the port refuses the start. Removal test: `TestOwnedDeleteGuard` sends a delete on an unbound target directly to the check and fails without it. `TestOwnedDeleteDenied` reads the denied audit entry for the refused operation.
- [ ] 2.3 Each process of each component checks each minute, also in maintenance mode.
- [ ] 2.4 The store check gets a store for its own directory only. The prefix `store-owner/` is reserved for audit sinks and imports.
- [ ] 2.5 The two servers of `openspec/changes/blob-store-owner/testdata/copied_database_test.go.txt` in the executable fixture from task 0.2 with the check, for checkpoints and purges. The same for a workspace, for plans and for job logs.

## 3. The surfaces

- [ ] 3.1 `GET /api/dustpan/v1/blob-store/owner` and `opendustpan store owner`, with the e2e step first, and the state in the installation status. Check: `TestReadOwner` checks the JSON fields. `TestReadOwnerGuard` sends a caller without `installation:store-check` directly to the handler and fails without its check. `TestReadOwnerDenied` reads the denied audit entry.
- [ ] 3.2 SECURITY. The takeover. Test: `TestTakeRefusals`, and a takeover that crashes after each step and then succeeds. Removal test: `TestOwnerTakeGuard` sends a stale digest, an owned target and a caller without the action directly to the check and fails without it. `TestOwnerTakeDenied` reads the denied audit entry for the refused operation.
- [ ] 3.3 The read-only settings, the four metrics, the warning at the stop and each hour.
- [ ] 3.4 A purge and a redaction that wait name the reason in their answers.
- [ ] 3.5 The guide: the danger first, then the takeover. The page of the SDK, the upgrade note and the terms in `GLOSSARY.md`. Add “Blob store marker” and “Blob store takeover” to `GLOSSARY.md`, each with its _Avoid_ line. Check both terms and run `make docs-lint`.

## 4. End to end

- [ ] 4.1 A real `pulumi up` on a server on a copy, while the original runs. The original still exports its state.
- [ ] 4.2 All servers stop and start again, and a purge ends with no administrator.

## 5. Cost

- [ ] 5.1 Measure a checkpoint save with a sweep on `make bench-s3`, with and without the check. Put the numbers into the design.
