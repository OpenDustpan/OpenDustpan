---
version: 1
---

Issue: none. The lead directed this change; no issue exists.

## Why

**Persona: operator.** An operator runs a server that holds one key-encryption key. The database, or a backup, has item keys that another key wraps, and nobody has that key any more. The server cannot open the history items of these item keys. Main says nothing about this at the start. After pull request #5592 a restore refuses such a backup, and no way to restore it exists.

Such a state can come from main: until that pull request, a restore on PostgreSQL of a backup that holds item keys only succeeded on a server with another key. That server then made new item keys with its own key.

The user path:

1. **Server start.** The operator starts the server. It refuses, names each missing key ID with the number of its item keys, and names the setting that accepts them.
2. **Server start.** The operator sets the exact IDs and starts again. The server stores one record and one audit entry for each ID.
3. **API.** The operator reads the records with `GET /api/dustpan/v1/accepted-missing-keys`.
4. **CLI.** The operator restores a backup with such item keys. `opendustpan restore --check-only` lists the missing keys. The operator names each one with `--accept-missing-key`.
5. **Docs.** `docs/guides/backup-restore-upgrade.md` says what is lost and to keep each key that still exists.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Start with item keys of a missing key | Each ID with its count, and `DUSTPAN_ACCEPT_MISSING_KEYS` | `opendustpan serve` with the lost key as the old key when it exists, else with the setting |
| Start with a named ID that wraps a data key | A data key cannot be accepted | `opendustpan serve` with that key |
| Start with a named ID that is the key of the server, or that no record names | The ID and the reason | `opendustpan serve` with the IDs of the error text |
| Restore of a backup with a missing key that the request does not name (`restore.keys-missing`) | Each ID with its counts | `opendustpan restore --server <url> --backup <id> --accept-missing-key <key ID>` |
| Restore that names a key that is not missing (`restore.key-not-missing`) | The ID | `opendustpan restore --check-only` |

## What Changes

- The start check of the server counts the item keys. It refuses an ID that the server does not hold and that no stored record accepts. This is a fix of main: ADR 151 decision 9 asks for it.
- NEW control table `accepted_missing_keys`, the one list of accepted missing keys. The setting of `serve` and the restore both write to it.
- NEW setting `DUSTPAN_ACCEPT_MISSING_KEYS` of `serve`: 1 to 20 exact wrapper IDs. It is not needed after the start that stored the records.
- NEW request field `acceptMissingKeys` of a restore and flag `--accept-missing-key`.
- NEW route that lists the records.

The start check and the two ways to accept a key land in one pull request, or in a stack that merges together. The check alone could stop an installation that runs today (lead, 2026-12-22).

Out of scope:

- A missing key of a data key or of an installation data key. It stays a refusal at the start and at a restore.
- A damaged record under a key that the server holds. This is the exclusion of the change `key-encryption-key-rotation`.
- A way to open the lost items.

Depends on:

- Pull request #5592 (the check of the staged records).

Next to the change `key-encryption-key-rotation`: an operator who still has both keys uses a rotation and needs nothing of this change. When both changes are on main, the item keys of an accepted ID do not count as a third ID at the start of a rotation. The change that lands second makes this edit.

## Usability

- The error text gives the exact IDs, so the operator guesses none.
- No value means "all".
- An accepted key gives up the items until the key is found. The records and the blobs stay, so a server that holds the key can still read them.

## What main already does

- The start check reads the wrapper IDs of the data keys and of the installation data keys, and not of the item keys. (read only) `pkg/secret/secret.go`, `CheckWrapper`. Proof: `rg -n 'ListItemKeyWrapperIDs' pkg/dustpan pkg/secret/secret.go` prints no line. A test on SQLite started a server with another key on a database that holds one item key only, and the start gave no error.
- When a session key version of the first key exists, the session key ring refuses the start. A restore empties the ring, so a server after a restore has no such refusal.
- Both baselines have the partial index `item_keys_wrapper` on the wrapper ID of the item keys that are not shredded.
- An item key opens the events of a Pulumi update, a stored plan or a job log. A data key seals the OpenTofu state.

## ADR check

**ADR 151: Redaction, and an item key for each history item** (decision 9 has no owner tag).

- Changed by: ADR 154, 210, 217, 220, 384 and 420. None of them changes decision 9. Current rule: this ADR with these.
- Quote 9: "The wrapper IDs of the item key records count in the start-up check of ADR 23 decision 3, as the wrapper IDs of data keys do."
- Effect: this change does what decision 9 says. An accepted ID is an exception that the ADR does not name. ADR 453 records it as "Changes ADR 151 decision 9".

**ADR 23: Secrets and the built-in key-encryption key** (no owner tag; a reviewed recommendation of an agent session that the owner allowed to become the decision).

- Decision that applies: 3. Changed by: ADR 41, 45, 47, 151, 217 and 237. Current rule: this ADR with these.
- Quote 3: "If the database holds wrapped keys, and the key is missing or does not match their wrapper ID, the server refuses to start. The error names the variable."
- Effect: the rule stays for each ID that no record accepts.

**ADR 217: Customer-managed keys for each namespace: the key hierarchy and rotation (owner)** (owner-tagged by its title).

- Changed by: ADR 220 (decision 18) and ADR 420 (decision 1). Current rule: this ADR with these.
- Quote 21: "A restore of a backup made before a rotation of the key-encryption key needs the old key-encryption key, because the backup holds the wraps under it."
- Quote 23: "**A restore of the installation** needs the key-encryption key. The check before apply (ADR 38 decision 3) opens each namespace key version."
- Conflict: possible. Both decisions say "needs" and give no exception. A restore that goes on without the key of some item keys is an exception. Decisions 21 and 23 have no "(owner)" mark of their own, and neither one says what happens when only item keys are lost. The owner decides (section "Open questions").

**ADR 30: Backups and restore** (no owner tag).

- Decision that applies: 7. Changed by: ADR 41 (decision 7); ADR 35, 38, 39, 42, 151, 210, 218, 248 and 281 change or extend other decisions.
- Quote 7: "If the manifest lists wrapper IDs, restore stops before it writes anything, unless the key gives one of them and opens one data key."
- Effect: ADR 453 records the exception for an accepted key, when the owner says yes.

**ADR 38: Restore through the server, in maintenance mode** (decision 3 has no owner tag).

- Changed by: ADR 42, 48, 70, 151, 210, 212 and 248.
- Quote 3: "A failed check stops the restore and leaves the live data as it was. A check-only request runs the same checks and applies nothing."
- Effect: the list of the missing keys comes from the staging area, before maintenance mode. Conflict: none.

## Open questions

**Q-1 (owner).** May a server start, and may a restore go on, without the key-encryption key of some item keys, when the operator names each missing key ID and sees what is lost? The recommendation of the lead is yes, for item keys only. Without it, a backup with records of two keys restores on no server, and the start check of ADR 151 decision 9 could stop an installation that runs today with no way out.

No part of this change is built before the answer. The start check does not merge without the way out, so it waits too. ADR 453 is reserved for the decision and is not written as accepted before the answer.
