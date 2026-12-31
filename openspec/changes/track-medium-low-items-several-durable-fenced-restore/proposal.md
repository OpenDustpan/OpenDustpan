---
version: 8
---

Issue: #670.

## Why

**Persona: operator.** An operator restores an installation while two server processes run. A kill of the process that holds the restore must not stop the restore, and a process that lost its claim must not change data. Main runs a restore as a durable operation with fenced steps. Two writes outside the database transaction had no check of the claim: the copy of the backup into a staging area, and the delete of the temporary blob keys. No test killed a real holder with two workers on one database.

The user path:

1. **API.** The operator starts a restore with `POST /api/dustpan/v1/restores`.
2. **API.** A worker claims the restore and runs its steps. The operator reads the state with `GET /api/dustpan/v1/restores/{id}`.
3. **Docs page.** The operator reads the several-instances guide and the backup guide for the behavior.

Errors the person may hit:

| Error | What the answer says | What helps |
| --- | --- | --- |
| No worker claimed work for 2 lease periods. | 503 with the code `worker.absent`. | `opendustpan serve --components worker` |
| A second start while a restore runs. | 409 with the code `restore.already-running` and the ID of the running restore. | `GET /api/dustpan/v1/restores/{id}` |
| A start or a cancel without the right `server:restore`. | 403 with the code `access.denied`. | Ask an administrator for the right. |

## What Changes

- The stage step checks the claim just before it copies the backup into its staging area.
- The cleanup step checks the claim just before it deletes the temporary blob keys of the restore.
- Two tests kill the holder of a restore, one inside the copy and one while the swap waits for its lock. A second worker on the same PostgreSQL database ends the restore.
- The tests of a refused start and a refused cancel check the denied audit entry.
- A restore that fails after its swap persists its failure under the claim before the cleanup, the audit entry and the end of the row. A replacement worker cannot end the restore succeeded.
- The swap marks the restored data unchecked in its transaction. Only validation that passes clears the mark. A failure before the swap or after the checks pass can leave the restore-owned maintenance mode. A failure between the swap and the end of the checks keeps maintenance mode, including a mode that an operator entered before the restore.
- While the checks run, no leave succeeds. After failed validation, the preferred way out is another restore whose data passes its checks.
- An explicit leave of unchecked data is a controlled override. It needs the action `server:maintenance`, names the exact failed restore ID, compares it in the transaction that ends the mode and writes an audit entry with the acknowledged risk. The override does not validate the data. The restore stays `failed` with its warning. The health probes disclose no restore details.
- The swap refuses when the right of the person who started the restore was revoked. This part comes in its own pull request (task 5.1).

Out of scope:

- Audit compare-and-swap and audit guards
- Shared database clock for expiry
- Sink lag and readiness gate
- Helm chart replicas

## Differences between the first draft and main

The first draft named a design that main does not have. This version states what main does.

| First draft | Main |
| --- | --- |
| The staging name `restore-staging-<restore-id>` is stored in the restore row. | The name comes from the restore ID and the claim token, so two holders never share an area. The stage step result holds the area. The hostile name test runs on both stores. |
| A start raises the failover version. | The swap raises the version of each restored namespace by one in its own transaction. A restore that stops after it entered maintenance mode raises it too. The version comes from the backup plus one, so it can equal the live version from before the restore, or be lower. This is a known defect of main (#5680), and not a promise. |
| Drop-old waits 12 times and ends with the code `restore.lock-wait`. | The cleanup waits 10 times, 5 s each, and ends the restore failed with a reason on the row and an audit entry. A restore that fails after its swap, also at this limit, could still end `succeeded` on main when its worker stopped before the row ends (#5912). This change fixes that: the failure record persists before the cleanup, and a replacement worker ends the restore failed. No request answers this error, so it has no code. |
| The codes `restore.running`, `restore.forbidden` and `restore.worker-absent`. | The codes `restore.already-running`, `access.denied` and `worker.absent`. |
| The 503 answer has Retry-After. | The answer names the command that starts a worker, as ADR 249 decision 6 says. It has no Retry-After, because a wait alone does not start a worker. |
| A canceled restore ends in the state canceled. | The operation ends canceled. The restore row ends failed with the text `restore canceled before the swap`. |
| The swap stores a swapped flag and the old-data name in the row. | The swap records its step in its own transaction. The name of the old data comes from the restore ID. |

## What main already does

- A fenced transaction checks the claim for the swap, before the drops of the areas and before a live blob write. On PostgreSQL the drops are in that transaction. On SQLite the removals of the files run after it. (`internal/store/postgres/restore_operation.go`, func `fencedRestore`, and the SQLite twin)
- The worker cases pause a holder before each step on both stores. (`pkg/store/storetest/restore_worker_cases.go`, funcs `testWorkerTakeover`, `testWorkerStaleHolder` and `testWorkerSwapKill`)
- The cleanup counts its waits and stops at the limit. (`pkg/backup/restore_drop_test.go`)
- The e2e suite restarts a server during a restore. (`e2e/ha_restore_test.go`, func `haRestartDuringRestore`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 72: Scale out on one database with durable operations** (not owner-tagged).

- Decisions that apply: 2 (current), 5 (extended).
- Changed by: ADR 73 changes decision 7; ADR 75 extends decision 10; ADR 103 changes decision 6; ADR 126 changes decision 6; ADR 151 extends decision 5; ADR 166 extends decision 1; ADR 240 extends decision 6; ADR 249 extends decision 11; ADR 280 extends; ADR 298 extends. Chain to the end: ADR 73, ADR 75, ADR 103, ADR 126, ADR 151, ADR 166, ADR 240, ADR 249, ADR 280, ADR 298, ADR 322, ADR 110, ADR 128, ADR 138, ADR 141, ADR 142, ADR 146, ADR 148, ADR 190, ADR 212, ADR 213, ADR 222, ADR 224, ADR 225, ADR 227, ADR 299, ADR 129, ADR 154, ADR 210, ADR 217, ADR 220, ADR 286, ADR 297, ADR 354, ADR 281, ADR 302, ADR 337, ADR 325, ADR 326, ADR 362.
- Current rule: this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298.
- Quote: "A lease per operation (L1). Each claimed operation has an expiry on the database clock. The worker that runs it extends the expiry. Each claim has a fencing token that increases on each takeover."
- Quote: "Control tables stay outside the restore swap. The installation, backups, restores, operations, steps and schedules tables are control tables. A restore does not replace them."
- Effect: Restore follows the lease with fencing token and keeps control tables outside the swap.
- Conflict: none.

**ADR 38: Restore through the server, in maintenance mode** (decision 9 is not owner-tagged).

- Decisions that apply: 9 (amended by ADR 471).
- Quote: "The server leaves maintenance mode when the restore ends, also after a failure."
- Changed by: ADR 471 changes decision 9: maintenance mode stays after a restore that failed after the swap until another restore passes its checks or an authorized explicit leave ends it. Chain to the end: ADR 471.
- Current rule: this ADR, with ADR 42, 48, 70, 151, 210, 212, 248, 471.
- Effect: After a failure between the swap and the end of the checks of the live data, the server keeps maintenance mode until another restore passes its checks or an authorized principal makes an explicit leave with the exact failed restore ID and acknowledged risk. A failure before the swap or after the checks pass can leave the restore-owned mode. Pre-existing maintenance stays.
- Conflict: none. On 31 December 2026 the project owner accepted RFC 151 option B with a controlled override. ADR 471 records the decision.

**ADR 471: A restore that failed after its swap keeps maintenance mode** (owner-tagged: all decisions).

- Decisions that apply: all (accepted).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Effect: Persist failure before cleanup, atomically mark swapped data unchecked, prevent a replacement worker from success, prefer a verified restore, and allow only an authorized explicit leave that names the exact failed restore ID, checked transactionally and audited with the acknowledged risk. Keep the failed state and warning. Never describe the override as validation. Health probes disclose no details.
- Conflict: none.

**ADR 280: Milestone 7: high availability on one database** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current).
- Changed by: ADR 281 extends decision 5; ADR 286 changes; ADR 298 extends decision 4; ADR 302 extends. Chain to the end: ADR 281, ADR 286, ADR 298, ADR 302, ADR 340, ADR 337, ADR 368, ADR 369, ADR 370.
- Current rule: this ADR, with ADR 281, 286, 298, 302.
- Quote: "A restore is a durable operation (owner). A restore becomes a durable operation of ADR 72. A `worker` process on any instance claims it and runs it, not the process that took the request."
- Effect: Restore runs as a durable operation on any worker with fenced steps that run again after takeover.
- Conflict: none.

**ADR 249: Components of the server process, and a start flag that selects them** (not owner-tagged).

- Decisions that apply: 2 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Two components for now: `api` and `worker`. - `api` runs each HTTP route: the Pulumi Cloud-compatible API, the TFE-compatible API, the tool-neutral APIs, the installation API and the console files. It starts a durable operation (it inserts the row), but it never claims one."
- Quote: "No worker. When no `worker` claimed work for 2 lease periods, an `api` process refuses each request that starts an operation, for example a backup or a restore, with 503 and the command that helps."
- Effect: The api process starts the restore row; only a worker process claims and runs its steps, and api refuses a start with 503 only after no worker claimed work for 2 lease periods.
- Conflict: none.

**ADR 322: No migrations or compatibility code before the first tag** (owner-tagged: decision 1).

- Decisions that apply: 1 (changed).
- Changed by: ADR 325 changes decision 1; ADR 325 changes decision 5; ADR 325 changes decision 6; ADR 326 extends decision 1; ADR 362 changes decision 5. Chain to the end: ADR 325, ADR 326, ADR 362, ADR 363.
- Current rule: this ADR, with ADR 325, 326, 362.
- Quote: "One baseline for each dialect until the first tag (owner). Each dialect keeps one numbered migration file, the baseline `pkg/store/<dialect>/migrations/<NNNN>_baseline.sql`."
- Effect: This change needs no schema change. The rule stays the constraint if a later task needs a column.
- Conflict: none.

## Open questions

none

On 31 December 2026 the project owner approved RFC 151 option B with a controlled override and ADR 471. One question was considered: does a restore continue when the right of the person who started it was revoked? The swap refuses a revoked right, and an expired right does not stop it (lead, 2026-12-22). Decisions 4 and 5 of the design give the reasons.

Tasks 5.1 and 5.2 keep this change open. They do not block the work above. Their own pull request comes after this one.
