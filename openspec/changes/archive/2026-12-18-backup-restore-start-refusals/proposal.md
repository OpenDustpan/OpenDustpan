---
version: 5
---

Issue: #3769, #3765.

## Why

**Persona: operator.** An operator starts a backup or a restore through the API or the CLI and reads the answer.

The user path:

1. **API.** `POST /api/dustpan/v1/backups` while a backup runs.
2. **CLI.** `opendustpan backup` prints the answer.
3. **API.** `POST /api/dustpan/v1/restores` for a backup that is missing, running, failed or unreadable.
4. **Docs page.** `docs/guides/backup-restore-upgrade.md`.

Errors and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A second backup start answers 409 with no backup ID. The CLI says to run the backup again, and a new run gives 409 again. | The answer names the running backup. | `GET /api/dustpan/v1/backups/{id}` |
| A second restore start answers 409 with no restore ID and no code. | The answer names the running restore. | `GET /api/dustpan/v1/restores/{id}` |
| A refused restore start writes no audit entry. | One entry of the action `server:restore` records the refusal. | `GET /api/dustpan/v1/audit` |

Evidence on main:

- The second backup start answers a text with no ID and no code. Proof: `internal/api/server/server.go` `classifyRegistry`: `return fail(http.StatusConflict, "a backup is already running")`.
- The error branch of `startRestore` writes the answer and returns. Proof: `internal/api/server/restores.go` `startRestore`: `if startErr != nil { h.writeError(ctx, w, startErr); return }`, and `appendServerChange` is after it.
- `backup.still-running` and `backup.ended-failed` exist already. Proof: `internal/errcode/catalog_backup.go`.

## What Changes

- New codes `backup.already-running` (argument `backup`) and `restore.already-running` (argument `restore`). The 409 of a second start names the running operation, found in the registry list.
- The CLI reads the code. It says that the server continues the named backup and gives the read of its state. It does not say to run the backup again. It accepts only an ID that `backup.ParseID` accepts.
- Each refused restore start writes one entry of the action `server:restore`: outcome `denied` for a 4xx, `failure` for a 5xx. The reason is the fixed text of the answer. The entry holds no pointer text and no object key.

Out of scope: codes for the 404 of an unknown backup, and any change to the store ports.

## Usability

- When the registry shows no running operation after the refusal (it ended in between) the answer stays the plain 409 without a code. The operator starts again and it works.

## ADR check

ADR 276 (every error answer has a code and its arguments): the change adds codes with arguments and keeps the catalog rules. Not owner-tagged for this change. The 409 without a code in the rare race is the existing answer, not a new one.

CLAUDE.md "Security code": a refusal is audited, and the 4xx entry has the outcome `denied`.

## Open questions

none

## Considered questions

Questions considered, each answered: the status of the second restore (409 stays), the list lookup instead of a port change (keeps the ports unchanged and other work in this area apart), the hostile ID in the CLI (refused by `ParseID`).
