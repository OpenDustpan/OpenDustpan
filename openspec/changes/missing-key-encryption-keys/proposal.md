---
version: 3
---

Issue: none. The lead directed this change; no issue exists.

## Owner decision of 31 December 2026

The owner approved separate exceptions for startup and restore for lost
encryption keys (`#5548`, 31 December 2026), recorded in ADR 486. The
default stays refusal. ADR 151 decision 9 and ADR 217 decisions 21 and 23
are amended narrowly. The exact limits:

- Startup requires an exact lost key ID in the startup configuration. A
  stored record from an earlier start or a restore does not replace it.
- Restore requires a separate explicit selection for each restore, after a
  preview of the counts. A selection from startup or from an earlier restore
  does not count.
- The server audits the loss, marks unreadable items and prohibits replay.
- Only proven historical event logs, obsolete plans and job logs qualify. A
  key kind or a content label alone is insufficient.
- The server never waives a missing key that protects state, secrets, an
  active plan, installation or namespace data keys, unknown material, or
  mixed uses.
- Required retained evidence needs an independently readable copy, or the
  exception remains blocked.
- The server never treats loss as authorized deletion.

## Why

**Persona: operator.** An operator runs a server that holds one
key-encryption key. The database, or a backup, has item keys that another key
wraps, and nobody has that key any more. The server cannot open the history
items of these item keys. Main says nothing about this at the start. After
pull request #5592 a restore refuses such a backup, and no way to restore it
exists.

Such a state can come from main: until that pull request, a restore on
PostgreSQL of a backup that holds item keys only succeeded on a server with
another key. That server then made new item keys with its own key.

The user path:

1. **Server start.** The server refuses, names each missing key ID with the
   number of its item keys, the items that block the exception and the
   setting that accepts an exact ID. It does this by default.
2. **Server start.** The operator reads the preview counts and names
   the exact lost IDs in `DUSTPAN_ACCEPT_MISSING_KEYS`. The server proves
   that every item under each ID is a historical event log, an obsolete plan
   or a job log. It refuses when any item protects state, secrets, an active
   plan, an installation or namespace data key, unknown material or a mixed
   use. It also refuses when required retained evidence has no independently
   readable copy. On acceptance it stores one record and one audit entry for
   each ID, marks each item key unreadable, and starts.
3. **API.** The operator reads the records with
   `GET /api/dustpan/v1/accepted-missing-keys` and sees each unreadable item
   in its normal list with metadata and an unreadable marker. A read or a
   replay of such an item fails with an error that names the key ID.
4. **CLI.** The operator previews a restore with
   `opendustpan restore --check-only`. It prints the preview restore ID and
   lists each missing key with counts of proven historical event logs,
   obsolete plans and job logs, plus items that block the exception. In a
   separate restore request, after the preview, the operator names the
   preview with `--preview-restore-id <id>` and each selected lost key ID
   with `--accept-missing-key <key ID>`. The restore sends `previewRestoreId`
   and the exact IDs. Another caller's preview and a preview whose complete
   proof changed refuse, also when the counts stay the same.
5. **Docs.** `docs/guides/backup-restore-upgrade.md` says what is lost, the
   limits of the exception, the audit and unreadable marks, the prohibition
   of replay, that loss is not deletion, and to keep each key that still
   exists. It says that required retained evidence needs an independently
   readable copy.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Start with item keys of a missing key | Each ID with its count, the setting and the blocking items | `opendustpan serve` with the lost key as the old key when it exists, else with `DUSTPAN_ACCEPT_MISSING_KEYS` with exact IDs |
| Start with a named ID that wraps a data key or an installation data key | The ID, the family and that the key cannot be accepted | `opendustpan serve` with that key |
| Start with a named ID that wraps state, secrets, an active plan, unknown material or mixed uses | The ID, each blocking item and its use | `opendustpan serve` with the key |
| Start with a named ID that blocks required retained evidence | Each item and that an independently readable copy is missing | Make or verify an independently readable copy, then `opendustpan serve` |
| Start with a named ID that is the key of the server, has no item key, or is not in the setting on this start | The ID and the reason | `opendustpan serve` with the IDs of the error text in `DUSTPAN_ACCEPT_MISSING_KEYS` |
| Restore of a backup with a missing key and no selection (`restore.keys-missing`) | The preview counts for each ID and each blocker | `opendustpan restore --server <url> --backup <id> --check-only`, then a restore with `--preview-restore-id <id>` and `--accept-missing-key <key ID>` |
| Restore with a selection but no current preview for that backup (`restore.preview-required`), a preview of another caller (`restore.preview-not-owner`) or a preview whose proof changed (`restore.preview-stale`) | The preview ID that is missing, of another caller or stale, and the counts | `opendustpan restore --check-only`, then repeat the restore with its preview and exact IDs |
| Restore that selects a key that is not missing (`restore.key-not-missing`) or is not acceptable (`restore.key-not-allowed`) | The ID, the reason and each blocking item | `opendustpan restore --check-only` |
| Restore that blocks required retained evidence | Each item and that an independently readable copy is missing | Make or verify an independently readable copy, then preview again |
| Read or replay of an unreadable item | The key ID and that the item is unreadable because the key is lost | Restore the lost key in `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` or the current key variable |

## What Changes

- The start check of the server counts the item keys and refuses each missing
  wrapper ID by default. This completes ADR 151 decision 9. A wrapper ID of
  another family that the process does not hold is refused by the five-family
  start check of this change and the change `key-encryption-key-rotation`, and
  the exception never accepts it. This is not the rule of main alone.
- NEW control table `accepted_missing_keys`, the record of each accepted lost
  key. Startup and restore both write to it. The record is history and an
  audit anchor. It never replaces the exact startup setting or the exact
  per-restore selection.
- NEW column `content` of `item_keys`: `events`, `plan`, `job-log` or
  `state`. It is a first filter only. The server proves each item's actual
  use from its records. Only proven historical event logs, obsolete plans and
  job logs can be accepted. A key kind or content label alone is
  insufficient. State, secrets, an active plan, installation or namespace
  data keys, unknown material and mixed uses are never accepted.
- NEW column `unreadable_at_ms` of `item_keys`: the unreadable mark of each
  item key under an accepted lost key. It is distinct from a shred and from
  the exclusion mark of a damaged record under a held key. A read or a
  replay of a marked item fails with an error. Nothing is deleted and no
  item becomes empty or "not found". No other record family has this column
  or an unreadable count.
- NEW proof of a lost key: every record that names the wrapper ID must be a
  proven historical event log, an obsolete plan or a job log. The proof reads
  the item records and their references. If any record protects another use,
  or its use is unknown or mixed, the ID is refused.
- NEW audit entry of kind `change` in the scope `@server` for each accepted
  lost key at startup and at restore, with the actor, the source, the key ID,
  the counts by proven use and the unreadable count. No key bytes.
- NEW rule for required retained evidence: if a live change record, incident
  record, retention rule or hold names an item under the lost key as required
  retained evidence, that item needs an independently readable copy, verified
  without the lost key. Without it the exception stays blocked and the answer
  names each item.
- NEW prohibition of replay: any operation that would replay, apply, rebuild
  or otherwise consume an unreadable item is refused. A lost key never
  authorizes a replay.
- NEW rule that loss is never authorized deletion: acceptance writes no
  redaction, shred, purge, tombstone or deletion ledger, deletes no row and
  deletes no blob. Retention acts only through its own authorized path.
- NEW setting `DUSTPAN_ACCEPT_MISSING_KEYS` of `serve`: 1 to 20 exact missing
  wrapper IDs. Each start while a key is lost needs the exact ID in the
  setting. The setting does not open the items and does not permit a replay.
- NEW restore preview with counts and a preview identity, request fields
  `acceptMissingKeys` and `previewRestoreId`, and flag `--accept-missing-key`.
  Each restore needs its own preview and its own explicit exact selection,
  after the preview. The selection is not inherited from startup, from an
  accepted record or from an earlier restore.
- NEW route that lists the accepted records and their unreadable counts.

The start check and the two ways to accept a key land in one pull request, or
in a stack that merges together. The check alone could stop an installation
that runs today (lead, 2026-12-22).

Out of scope:

- A missing key of a data key or of an installation data key, or of an item
  key that protects state, secrets or an active plan. The owner decision of
  31 December 2026 forbids waiving these keys. They stay a refusal at the
  start and at a restore.
- A damaged record under a key that the server holds. This is the exclusion
  of the change `key-encryption-key-rotation`.
- A way to open the lost items.
- Any deletion, redaction, shred or purge of an unreadable item.

Depends on:

- Pull request #5592 (the check of the staged records).

Next to the change `key-encryption-key-rotation`: an operator who still has
both keys uses a rotation and needs nothing of this change. When both changes
are on main, the item keys of an accepted ID do not count as a third ID at
the start of a rotation, and not as records under the old ID when the old key
of a started rotation is lost (row 5a of its start-up table), only when the
owner-approved proof holds and the exact ID is in the startup configuration.
An exclusion then also takes an item key under an accepted ID whose blob is
absent. The change that lands second makes these edits. Before this change
lands, an installation with one item key under a lost key cannot rotate its
key.

## Usability

- The error text gives the exact IDs and the blocking uses, so the operator
  guesses none.
- No value means "all". The setting and the restore selection take exact IDs
  and a wildcard is refused.
- An accepted key gives up the items until the key is found. The records and
  the blobs stay, so a server that holds the key can still read them.
- The preview comes before the selection. A stale preview is refused, so the
  operator sees the counts that the selection applies to.
- A read never returns an empty value or "not found" for an unreadable item.

## What main already does

- The start check reads the wrapper IDs of the data keys and of the
  installation data keys, and not of the item keys. (read only)
  `pkg/secret/secret.go`, `CheckWrapper`. Proof:
  `rg -n 'ListItemKeyWrapperIDs' pkg/dustpan pkg/secret/secret.go` prints no
  line. A test on SQLite started a server with another key on a database that
  holds one item key only, and the start gave no error.
- When a session key version of the first key exists, the session key ring
  refuses the start. A restore empties the ring, so a server after a restore
  has no such refusal.
- Both baselines have the partial index `item_keys_wrapper` on the wrapper ID
  of the item keys that are not shredded.
- An item key opens the events of a Pulumi update (`pkg/stack/event_seal.go`,
  functions `sealEvents` and `openEvents`), a stored plan or a job log
  (`pkg/job`). The key of an update has the kind `state` (`UpdateItem` in the
  same file), although it seals no state. Proof:
  `rg -n 'SealContents?\(ctx' pkg internal --glob '*.go' --glob '!*_test.go'`
  finds only these callers outside `pkg/secret` and the conformance suites.
  A data key seals the OpenTofu state, and nothing seals a checkpoint blob.

## ADR check

**ADR 151: Redaction, and an item key for each history item** (approved by
the owner: "The owner approved every decision of this ADR on 2026-10-17,
after review rounds 1 and 2 of the pull request that adds it.").

- Changed by: ADR 154, 210, 217, 220, 384, 420 and 486. None of them changes
  decision 9 before this decision. Current rule: this ADR with these and ADR
  486.
- Quote 9: "The wrapper IDs of the item key records count in the start-up
  check of ADR 23 decision 3, as the wrapper IDs of data keys do."
- Effect: this change does what decision 9 says. **Changed by the owner on 31
  December 2026, recorded in ADR 486:** decision 9 gets a narrow exception for
  startup and restore, with refusal as the default. ADR 486 records "Changes
  ADR 151 decision 9 (owner, 2026-12-31)" with every limit of the owner
  decision.
- Decision 1 says that the item key will also seal the checkpoints of an
  update and the OpenTofu state. Main does not do this yet. The exception
  never covers such a key (design decision 11). The owner decision also
  forbids waiving any key that protects state. Conflict: none.

**ADR 23: Secrets and the built-in key-encryption key** (no owner tag; a
reviewed recommendation of an agent session that the owner allowed to become
the decision).

- Decision that applies: 3. Changed by: ADR 41, 45, 47, 151, 217 and 237.
  Current rule: this ADR with these.
- Quote 3: "If the database holds wrapped keys, and the key is missing or
  does not match their wrapper ID, the server refuses to start. The error
  names the variable."
- Effect: refusal stays the default for each ID. Only the narrow exception of
  the owner decision of 31 December 2026, recorded in ADR 486 as a change to
  ADR 151 decision 9, can accept an exact lost ID for item keys. It never
  accepts an ID that protects state, secrets, an active plan, data keys,
  unknown material or a mixed use. ADR 486 does not change ADR 23 decision 3.

**ADR 217: Customer-managed keys for each namespace: the key hierarchy and
rotation (owner)** (owner-tagged by its title).

- Changed by: ADR 220 (decision 18), ADR 420 (decision 1) and ADR 486
  (decisions 21 and 23). Current rule: this ADR with these and ADR 486.
- Quote 21: "A restore of a backup made before a rotation of the
  key-encryption key needs the old key-encryption key, because the backup
  holds the wraps under it."
- Quote 23: "**A restore of the installation** needs the key-encryption key.
  The check before apply (ADR 38 decision 3) opens each namespace key
  version."
- Effect: **amended narrowly by the owner on 31 December 2026, recorded in
  ADR 486.** Refusal stays the default. A restore can go on only after a
  preview of counts and a separate explicit selection per restore of each
  exact lost key ID, and only for proven historical event logs, obsolete
  plans and job logs. The other limits of the owner decision apply in full.
  ADR 486 records "Changes ADR 217 decisions 21 and 23 (owner, 2026-12-31)".

**ADR 30: Backups and restore** (no owner tag).

- Decision that applies: 7. Changed by: ADR 41 (decision 7); ADR 35, 38, 39,
  42, 151, 210, 218, 248 and 281 change or extend other decisions.
- Quote 7: "If the manifest lists wrapper IDs, restore stops before it writes
  anything, unless the key gives one of them and opens one data key."
- Effect: refusal stays the default. The owner-approved narrow exception of
  31 December 2026, recorded in ADR 486 as a change to ADR 217 decisions 21
  and 23, permits a restore only with the preview, the separate explicit
  per-restore selection and the proof of allowed use. ADR 486 does not change
  ADR 30 decision 7.

**ADR 38: Restore through the server, in maintenance mode** (decision 3 has
no owner tag).

- Changed by: ADR 42, 48, 70, 151, 210, 212 and 248.
- Quote 3: "A failed check stops the restore and leaves the live data as it
  was. A check-only request runs the same checks and applies nothing."
- Effect: the list of the missing keys and the preview come from the staging
  area, before maintenance mode. The selection is separate from the preview.
  Conflict: none.

## Open questions

Open questions: none. The owner answered the two questions on 31 December
2026 with the decision at the top of this proposal.

| Question considered | Answer |
| --- | --- |
| Q-1: May a server start when the main key of some old event logs, plans or job logs is lost? | Yes, separate from restore, only with an exact lost key ID in the startup configuration on each start and only with the proof and limits of the owner decision. Default refusal stays. |
| Q-2: May a restore go on when the main key of some old event logs, plans or job logs is lost? | Yes, separately, only after a preview of counts and a separate explicit selection in each restore, with the same proof and limits. A selection from startup or an earlier restore does not count. |
| May a key that protects state, secrets, an active plan, installation or namespace data keys, unknown material or mixed uses be waived? | No. A key kind or content label alone is not proof. |
| May the exception go on when required retained evidence has no independently readable copy? | No. The exception stays blocked and names each item. |
| Does loss authorize deletion or replay? | No. Loss is never authorized deletion, and replay of an unreadable item is prohibited. |

ADR 486 records the accepted decision of 31 December 2026: the narrow
changes to ADR 151 decision 9 and ADR 217 decisions 21 and 23, the default
refusal and each limit of the owner decision. ADR 151 decision 22 and ADR 30
decision 8 stay unchanged. No part of this change is built until its tasks
run.
