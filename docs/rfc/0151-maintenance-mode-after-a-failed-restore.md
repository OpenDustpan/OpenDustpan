---
rfc: 151
title: Maintenance mode after a restore that failed after its swap
status: discussing
created: 2026-12-23
---

# RFC 151. Maintenance mode after a restore that failed after its swap

Status: discussing. It waits for the answer of the project owner. A yes changes ADR 38 decision 9.

## Problem

ADR 38 decision 9 says: "The server leaves maintenance mode when the restore ends, also after a failure."

A restore swaps the data of the backup in, and then it checks the live data. If a check fails, or if the restore stops between the swap and the end of the checks, the live data is new and nobody checked it. The sentence of ADR 38 opens the installation in this state. A Pulumi or OpenTofu run can then read wrong state and change real infrastructure with it.

A failure before the swap has no such risk, because the live data did not change.

## Options

- **A. Do nothing.** The server leaves the mode after each failure. The tools work again at once, on data that did not pass its checks.
- **B. Keep the mode after a failure between the swap and the end of the checks.** The mode stays until an administrator ends it, or until a new restore passes its checks. The tools stay closed until a person acts.
- **C. Keep the mode after each failure.** This also closes the installation after a failure that changed nothing, for example a damaged backup.

## Proposal

Option B. The new text of ADR 38 decision 9 is: "The server leaves maintenance mode when the restore ends. After a failure between the swap and the end of the checks of the live data, the mode stays until an administrator ends it or a new restore passes its checks."

The rules of option B:

1. A failure or a cancel before the swap leaves the mode that the restore entered, as today.
2. A failure after the checks passed leaves the mode too. The restore still ends `failed`.
3. While the mode stays, `GET /api/dustpan/v1/maintenance` names the restore, the code `restore.data-unchecked` and a fixed text.
4. An administrator ends the mode with one call: `POST /api/dustpan/v1/maintenance/leave` with the ID of that restore. The audit log then has an entry with the person who ended the mode, the restore and the code. A leave that does not name that restore changes nothing and writes a denied entry.
5. The other way out is a new restore. When its data passes the checks, the server leaves the mode.
6. If the restored access tables hold no administrator that a person can use, `opendustpan host create-temp-admin` makes a temporary administrator on the host. That person uses rule 4 or rule 5.
7. Another part of the server that leaves the mode by itself, for example the end of an audit chain change, does not end this mode.

The cost: after such a failure, an installation stays closed until a person acts, also at night.

## Open questions

- Does the project owner accept option B and the new text of ADR 38 decision 9?

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The mode and its reason belong to one installation.

## Outcome

Empty until the project owner answers.
