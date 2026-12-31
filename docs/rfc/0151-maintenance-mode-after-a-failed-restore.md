---
rfc: 151
title: Maintenance mode after a restore that failed after its swap
status: accepted
adr: 471
created: 2026-12-23
---

# RFC 151. Maintenance mode after a restore that failed after its swap

Status: accepted. On 31 December 2026 the project owner accepted option B with a controlled override. [ADR 471](../adr/0471-a-restore-that-failed-after-its-swap-keeps-maintenance-mode.md) changes ADR 38 decision 9 and records the rules.

## Problem

ADR 38 decision 9 says: "The server leaves maintenance mode when the restore ends, also after a failure."

A restore swaps the data of the backup in, and then it checks the live data. If a check fails, or if the restore stops between the swap and the end of the checks, the live data is new and nobody checked it. The sentence of ADR 38 opens the installation in this state. A Pulumi or OpenTofu run can then read wrong state and change real infrastructure with it.

A failure before the swap has no such risk, because the live data did not change.

## Options

- **A. Do nothing.** The server leaves the mode after each failure. The tools work again at once, and no script changes. No installation stays closed because its server has no `--backup-target` or because the stored ID of the restore is damaged. The cost: the tools work on data that did not pass its checks.
- **B. Keep the mode after a failure between the swap and the end of the checks.** The mode stays until an administrator ends it, or until a new restore passes its checks. No tool reads data that nobody checked, and a failure that changed nothing does not close the installation. The cost: the tools stay closed until a person acts.
- **C. Keep the mode after each failure.** This is one simple rule for each failed restore, and a person looks at each one. The cost: it also closes the installation after a failure that changed nothing, for example a damaged backup.

## Proposal

Option B is the recommendation. It closes the installation only when the live data is new and nobody checked it. In that state, wrong state can change real infrastructure, and that is worse than tools that wait for a person. Option A accepts that risk. Option C closes the installation also when the live data did not change.

The new text of ADR 38 decision 9 is: "The server leaves maintenance mode when the restore ends. After a failure between the swap and the end of the checks of the live data, the mode stays until an administrator ends it or a new restore passes its checks."

The rules of option B:

1. A failure or a cancel before the swap leaves the mode that the restore entered, as today.
2. A failure after the checks passed leaves the mode too. The restore still ends `failed`.
3. While the mode stays, `GET /api/dustpan/v1/maintenance` names the restore, the code `restore.data-unchecked` and a fixed text.
4. An administrator ends the mode with one call: `POST /api/dustpan/v1/maintenance/leave` with the ID of that restore. The audit log then has an entry with the person who ended the mode, the restore and the code. A leave that does not name that restore changes nothing and writes a denied entry.
5. The other way out is a new restore. When its data passes the checks, the server leaves the mode. If an operator entered the mode before the failed restore, the mode stays also then, and a leave with no ID ends it.
6. If the restored access tables hold no administrator that a person can use, `opendustpan host create-temp-admin` makes a temporary administrator on the host. That person uses rule 4 or rule 5.
7. Another part of the server that leaves the mode by itself, for example the end of an audit chain change, does not end this mode.
8. The swap marks the data as not checked in its own transaction, and the end of the checks clears the mark. So the rules also apply while the restore runs. Between the swap and the end of the checks the server refuses each leave. The refusal has the code `maintenance.restore-unchecked` and the ID of the restore that runs. This applies to a leave with no ID, with the ID of an earlier restore and with the ID of this restore. It applies to the leave of an audit chain change too. The restore then ends the mode itself, or it fails and rule 4 applies. Before the swap a leave works as today: the swap then finds that the mode ended, and the restore changes no data.

The costs for the owner:

- After such a failure, an installation stays closed until a person acts, also at night.
- A script that leaves the mode with an empty body gets 409 in this state. Today it gets 200. The script must read the ID and send it, and a person must decide about the data first.
- A server that started with no backup target cannot end this mode. `GET` does not name the restore, a leave with no ID answers 409 with the ID, and a leave with the ID answers 503. The way out is a restart with `--backup-target`.
- In a rolling upgrade, a server of the older version does not know the record of the failure. If it takes the restore over after that record, it ends the operation with `ErrUnknownStep`. The mark that the swap set stays. What happens then depends on the server that ends the row of the restore first. A server of the new version reads the mark and keeps the mode. A server of the older version does not know the mark: it leaves the mode that the restore entered, and the installation opens with data that nobody checked. The installation is then in the state `normal`, where a leave answers 200 and changes nothing. The mark stays in the row. It has an effect only after a person enters maintenance mode again: a leave with no ID then answers 409. If the older server runs the swap itself, it sets no mark and leaves the mode as today. The operator must start no restore during a rolling upgrade, and must start no upgrade while a restore runs. The guides say so.
- The stored ID of the restore that keeps the mode can be damaged. Then the read of the mode, the leave and the enter of the next restore fail. The API has no way out. The server never writes such an ID, so only a write to the database from outside can cause it. An operator must fix the ID in the `restores` table.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The mode and its reason belong to one installation.

## Outcome

On 31 December 2026 the project owner accepted option B with a controlled override. [ADR 471](../adr/0471-a-restore-that-failed-after-its-swap-keeps-maintenance-mode.md) changes ADR 38 decision 9 and records these rules:

- The restore persists its failure under the claim before the cleanup. The swap marks the restored data unchecked in its transaction. Only validation that passes clears the mark. A replacement worker cannot convert the failure to success.
- A failure before the swap or after the checks pass can leave the maintenance mode that the restore entered. The mode that an operator entered stays. A failure between the swap and the end of the checks keeps maintenance mode.
- While the checks run, no leave succeeds. After failed validation, the preferred way out is another restore whose data passes its checks. The explicit leave is a controlled override.
- Only a principal with the action `server:maintenance` can make the explicit leave. It names the exact failed restore ID. The store checks the ID in the transaction that ends the mode. The audit entry names the person, the restore, the failure code and the acknowledged risk.
- The override does not validate the data. The restore stays `failed` and keeps its visible warning. The server never describes the override as validation. The health probes disclose no details of the restore.
