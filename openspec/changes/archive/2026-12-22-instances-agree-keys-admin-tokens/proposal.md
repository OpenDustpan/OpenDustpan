---
version: 1
---

Issue: #670 (items M12 and M24).

## Why

Persona: operator who runs several `opendustpan serve` processes on one PostgreSQL database.

Each process reads its own files and environment. Two settings do harm when they differ between the processes:

- **The audit signing key.** A process that meets a checkpoint of a key that it does not know reports a mismatch. The mismatch is stored, no process signs for that scope again, and only a new epoch ends the alarm. So a wrong setting looks like a changed audit log.
- **The bootstrap admin tokens.** The subject of a token is its position in the list. With another order, one token has two subjects, and an OpenTofu lock that one instance gave fails on another instance.

The path after this change:

1. **Docs page.** The operator reads "The audit signing key" and "Bootstrap admin tokens" in `docs/guides/several-instances.md`.
2. **Start.** Each start compares its key and its tokens with one record of the installation in the database. It records a new key or a new token, or it refuses to start.
3. **API.** `GET /api/dustpan/v1/audit-signing-keys` and `GET /api/dustpan/v1/bootstrap-tokens` show the record. A `DELETE` removes one row.

| Error | What the answer says | What helps |
| --- | --- | --- |
| The start does not know a recorded signing key. | The name of the setting and one line for each missing public key, in the form of the verify keys file. | Copy the line into the file that `--audit-verify-keys-file` names, and start again. |
| The record is damaged, or its salt is lost. | The table, the ID of the row and the section of the guide. | The statements of "Repair the record". |
| A token is recorded for another position. | The name of the setting, the position in the list, the recorded position and the ID of the row. Never the token. | Give the tokens in the recorded order, or `DELETE /api/dustpan/v1/bootstrap-tokens/{id}`. |

## Evidence

- Each process reads its own key files: (read only) `cmd/opendustpan/auditcheckpoints.go`, `checkpointOptions`.
- An unknown key ID is a mismatch: (read only) `pkg/audit/checkpoint.go`, `Signer.Verify` returns `ErrCheckpointMismatch` when no key has the key ID. The existing test `TestAuditCheckpointsAreWrittenAndChecked` in `pkg/dustpan/auditcheckpoints_test.go` shows that the mismatch stays after the operator adds the key, until a new epoch.
- The subject is the position: (read only) `pkg/identity/identity.go`, `NewStaticTokens`.
- No code compares either setting on main. `rg -n 'signing_keys|bootstrap_tokens' internal/store pkg` prints nothing at `e839f3edd`.

## Fix boundary

- One record for the installation, in control tables: the public keys that signed, and for each position a verifier of each token that it had.
- One start step that compares and records in one transaction under a lock, before the server answers a request.
- Two routes to read the record and two routes to delete one row.
- The documented order of a planned change.

Out of scope:

- A list of the live instances, a heartbeat or a comparison with the instance rows (ADR 72).
- The key-encryption key (M11), the audit sinks (M15) and the other settings (M14, M18). The last two get a later change of their own.
- A process that already runs and does not know the new key. The record cannot show it, because the record does not know the running processes. The docs page gives the order that prevents it.
- A token that only some instances have. Such a token fails with 401 on the other instances, and it never gets another subject.

## Decisions

Decided by the lead (the delegate of the maintainer). These are not ADRs:

- A start that does not agree refuses, and the error names the setting (M12 and M24).
- A planned change works instance by instance, with the old and the new value accepted.
- The comparison uses one record of the installation, not a list of instances.
- A single server with a new signing key that does not know the recorded key refuses too.
- The record holds the public key, so that the error can show the line to copy.
- The first start with no record starts and writes the record.
- The verifier of a token is a memory-hard hash with one random salt of the installation.

## ADR check

**ADR 72: Scale out on one database with durable operations.** The owner decided it. Changed by ADR 73, 75, 103, 126, 151, 166, 240, 249, 280 and 298. Current rule: "this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298".

- Decision 2: "There is no instance registry." Decision 11: "The row is not a liveness lease: nothing renews it, and nothing reads it to decide that an instance is live."
- Effect: no conflict. The record names keys and tokens, not processes. No code reads the instance rows for the check. The name of the instance that wrote a row is a label for a person.
- Decision 5: "Control tables stay outside the restore swap." Effect: the new tables are control tables, so a restore keeps the live record.

**ADR 60: The audit log is a port.** Not owner-tagged. Changed by ADR 63, 64, 65, 68, 72, 126, 151, 210, 240, 281 and 334. Decision 18: "The signing key comes from the file that `DUSTPAN_AUDIT_SIGNING_KEY_FILE` names". Effect: no conflict. The record holds a public key only. The server never takes a verify key from the record by itself.

**ADR 6: Identity.** Not owner-tagged. Changed by ADR 17, 52, 53, 237 and 339. "The bootstrap adapter is a single static admin token from `DUSTPAN_ADMIN_TOKEN` (environment only, never a flag, at least 32 bytes, compared in constant time)." Effect: no conflict. Sign-in does not read the record.

**ADR 420: Purpose keys.** Owner-tagged. Changed by ADR 426 (decision 4). Decision 1: "A **purpose key** is a key that the server computes in memory from one key version for one purpose". Effect: no conflict. The verifier comes from a token and a random salt. It comes from no key version, and it is no key.

**ADR 285: Local users.** Decisions 6 and 7 are PM decisions. Changed by ADR 297, 301, 312, 320, 333 and 372. "The defaults are 19456 KiB of memory", and the "password hashes of one instance share a memory budget of 80 MiB". Effect: no conflict. The start uses the same hasher with a budget of the same size, one hash at a time, before the first sign-in can run.

**ADR 63: Installation settings.** Not owner-tagged. Changed by ADR 124 (decision 1). Decision 10: "The server stores no other copy of the last configuration." Effect: no conflict. The record is no copy of a setting: it holds the public keys that signed checkpoints and the tokens that had a subject. The settings are the name of a file and a secret.

**ADR 17: Every feature has a REST API.** Not owner-tagged. Changed by ADR 30, 210, 222, 224, 266, 305 and 326. Effect: each part of the record has a route to read it and a route to delete it, with an action on `@server`.

**ADR 322: No migrations before the first tag.** Changed by ADR 325, 326 and 362. Effect: the tables go into the baseline of each dialect.

## Open questions

Open questions: none.

Considered and answered:

- Must one key be the current key? No. Each start must know every recorded key. So no pointer exists that an old replica can move back, and a return to an earlier key needs no action: the key is in the record.
- What if the public key of a recorded key is lost? The refusal and the API show it.
- What if the operator does not want to know a recorded key again? Start with `--audit-checkpoints=false` and without `--audit-signing-key-file` and `--audit-verify-keys-file`, delete the row, and start with the two settings and checkpoints on.
- What does a token change at a position mean? A replacement. The old and the new token have the same subject.
- Can an operator retire the first token and keep the second one? Yes: replace the first token with a new one and discard it. A shorter list moves the second token, and the start refuses it.
- Is the stored verifier safe? See decision 4 of the design.
- When is the record empty? On a new database, for the keys until the first start with signed checkpoints, and after a person deleted the rows. The next start writes it. No upgrade gives an empty record before the first tag: a database of another baseline does not open (ADR 322 and 324). The tables are in the baseline that the first tag ships.

An adversarial second pass by a model of another provider was not done, because none is available in this environment.
