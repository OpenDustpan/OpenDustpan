---
version: 2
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
- NEW column `content` of `item_keys`: `events`, `plan`, `job-log` or `state`. Only the first three can be accepted. So an accepted key never covers a state, also after ADR 151 decision 1 is built (design decision 9).
- NEW setting `DUSTPAN_ACCEPT_MISSING_KEYS` of `serve`: 1 to 20 exact wrapper IDs. It is not needed after the start that stored the records.
- NEW request field `acceptMissingKeys` of a restore and flag `--accept-missing-key`.
- NEW route that lists the records.

The start check and the two ways to accept a key land in one pull request, or in a stack that merges together. The check alone could stop an installation that runs today (lead, 2026-12-22).

Out of scope:

- A missing key of a data key or of an installation data key, or of an item key that protects state. It stays a refusal at the start and at a restore. An exception for one of these needs a new question to the owner.
- A damaged record under a key that the server holds. This is the exclusion of the change `key-encryption-key-rotation`.
- A way to open the lost items.

Depends on:

- Pull request #5592 (the check of the staged records).

Next to the change `key-encryption-key-rotation`: an operator who still has both keys uses a rotation and needs nothing of this change. When both changes are on main, the item keys of an accepted ID do not count as a third ID at the start of a rotation, and not as records under the old ID when the old key of a started rotation is lost (row 5a of its start-up table). An exclusion then also takes an item key under an accepted ID whose blob is absent. The change that lands second makes these edits. Before this change lands, an installation with one item key under a lost key cannot rotate its key.

## Usability

- The error text gives the exact IDs, so the operator guesses none.
- No value means "all".
- An accepted key gives up the items until the key is found. The records and the blobs stay, so a server that holds the key can still read them.

## What main already does

- The start check reads the wrapper IDs of the data keys and of the installation data keys, and not of the item keys. (read only) `pkg/secret/secret.go`, `CheckWrapper`. Proof: `rg -n 'ListItemKeyWrapperIDs' pkg/dustpan pkg/secret/secret.go` prints no line. A test on SQLite started a server with another key on a database that holds one item key only, and the start gave no error.
- When a session key version of the first key exists, the session key ring refuses the start. A restore empties the ring, so a server after a restore has no such refusal.
- Both baselines have the partial index `item_keys_wrapper` on the wrapper ID of the item keys that are not shredded.
- An item key opens the events of a Pulumi update (`pkg/stack/event_seal.go`, functions `sealEvents` and `openEvents`), a stored plan or a job log (`pkg/job`). The key of an update has the kind `state` (`UpdateItem` in the same file), although it seals no state. Proof: `rg -n 'SealContents?\(ctx' pkg internal --glob '*.go' --glob '!*_test.go'` finds only these callers outside `pkg/secret` and the conformance suites. A data key seals the OpenTofu state, and nothing seals a checkpoint blob.

## ADR check

**ADR 151: Redaction, and an item key for each history item** (approved by the owner: "The owner approved every decision of this ADR on 2026-10-17, after review rounds 1 and 2 of the pull request that adds it.").

- Changed by: ADR 154, 210, 217, 220, 384 and 420. None of them changes decision 9. Current rule: this ADR with these.
- Quote 9: "The wrapper IDs of the item key records count in the start-up check of ADR 23 decision 3, as the wrapper IDs of data keys do."
- Effect: this change does what decision 9 says. **Conflict: yes, for the accepted ID.** It is an exception to a decision that the owner approved, so the owner decides (Q-1). With a yes, ADR 453 records it as "Changes ADR 151 decision 9 (owner)".
- Decision 1 says that the item key will also seal the checkpoints of an update and the OpenTofu state. Main does not do this yet. The exception does not cover such a key (design decision 9). Conflict: none.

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

Two questions are open, for the owner. Background: one main key (the key-encryption key) protects the other keys of an installation. Each Pulumi update, saved plan and job log also has a small key of its own. Today it opens only the event log of that update, that plan or that job log. The exceptions below never cover a small key that protects state.

**Q-1 (owner). May a server start when the main key of some old event logs, plans or job logs is lost, if the operator names that exact lost key in a setting?** Today the server starts and says nothing, although ADR 151 says that it must refuse. This change adds that refusal together with this way out.

- Yes: the server refuses at first and names the lost key and the number of items. It starts after the operator names the key, and it records that choice.
- No: the refusal is not added now, because it could stop an installation that runs today. The server goes on starting without a refusal, and an installation in this state can never change its main key.
- Recommendation: yes, because the loss becomes visible and nobody is locked out.

**Q-2 (owner). May a restore go on when the main key of some old event logs, plans or job logs is lost, if the operator names that exact lost key in the request?** The owner decided in ADR 217 that a restore needs the main key, so this is an exception. It needs a yes to Q-1.

- Yes: a preview shows how many event logs, plans and job logs stay unreadable. The operator names the key and gets everything else back.
- No: such a backup cannot be restored without the lost key, although its state and secrets are readable.
- Recommendation: yes, because without it a few unreadable logs block the recovery of a whole installation.

No part of this change is built before the answers. The start check does not merge without the way out, so it waits too. ADR 453 is reserved for the decision and is not written as accepted before the answers.
