## Context

The start check of main does not read the item keys, and a restore refuses a
backup with item keys of another key. This change makes the start check
complete and gives one narrow way to go on without a lost key.

The owner approved separate exceptions for startup and restore for lost
encryption keys on 31 December 2026 (`#5548`), recorded in ADR 486. The
default stays refusal. ADR 151 decision 9 and ADR 217 decisions 21 and 23
are amended narrowly. Startup requires an exact lost key ID in the startup
configuration. Restore requires a separate
explicit selection for each restore, after a preview of the counts. The
server audits the loss, marks unreadable items and prohibits replay. Only
proven historical event logs, obsolete plans and job logs qualify. The
server never waives a missing key that protects state, secrets, an active
plan, installation or namespace data keys, unknown material or mixed uses. A
key kind or a content label alone is insufficient. Required retained
evidence needs an independently readable copy, or the exception remains
blocked. The server never treats loss as authorized deletion.

## Decisions

1. **One list of accepted lost keys, as history.** NEW control table
   `accepted_missing_keys` has one row for each accepted lost wrapper ID and
   source: the ID, the source (`setting` or `restore`), the instance ID or
   the restore ID, the preview restore ID for a restore, the actor, the time,
   the count of accepted item keys, the counts of those item keys by proven
   use and the audit hash. A backup leaves the table out, and a restore keeps
   the live rows. The server never deletes or changes a row. A row is
   history, an audit anchor and the cause of the unreadable marks. It never
   authorizes a later start without the exact ID in the startup setting, and
   it never authorizes a later restore without a new preview and a new
   explicit selection. **Only item keys can be accepted.** The counts of
   accepted items are item key counts. A data key, installation data key,
   session key version or idempotency server key under the same wrapper ID
   is a blocker count in the record and the answer, never an unreadable
   item. The new column `unreadable_at_ms` of decision 4 exists only on
   `item_keys` for that reason.
2. **Default refusal and the exact startup setting.** `startUp` reads the
   wrapper IDs of the five families that the key-encryption key wraps,
   including the item keys that are not shredded. It refuses each ID that
   the server does not hold, unless the exact ID is in
   `DUSTPAN_ACCEPT_MISSING_KEYS` and the proof of decision 3 accepts it.
   `DUSTPAN_ACCEPT_MISSING_KEYS` holds 1 to 20 exact wrapper IDs, each with 1
   to 256 printable ASCII characters and no space or comma, separated by
   commas. A wildcard, a prefix, a repeated ID and an empty entry are
   refused. Each start while a key is lost needs the exact ID in this
   setting. A row in `accepted_missing_keys` from an earlier start or a
   restore does not replace it.
   - The start checks every named ID and refuses the whole start when one
     named ID is the ID of a held key, has no item key, fails the proof of
     decision 3, is a blocker of decision 6, or is not named for another
     missing ID that exists. It writes nothing on a refusal.
   - On acceptance, one transaction writes the rows (source `setting`,
     instance ID, actor, time, counts), one audit entry for each ID and the
     unreadable marks of decision 4. Then the server starts. The text names
     each missing ID (20 at most, with the count of the rest), its number of
     item keys, the blocking uses and the setting.
   - An ID that the server holds needs no setting. A server with no missing
     ID starts as on main.
3. **Proof of allowed use.** A key is accepted only when the server proves,
   from the stored records and their references, that every item key under
   the wrapper ID opens only a historical event log, an obsolete plan or a
   job log. The proof is a function in the transaction of the writer and has
   the same result for the preview, the startup check, the restore check and
   a test. The `content` column of decision 11 is a first filter only. A key
   kind or content value alone is insufficient.
   - Every record of the five families that names the wrapper ID is part of
     the proof. A data key (a namespace data key when that hierarchy lands),
     an installation data key, a session key version or the idempotency
     server key under the ID refuses it. These protect state, secrets or
     installation keys.
   - For each item key, the proof reads the item record that the item key
     seals. The item must be exactly one of these proven uses:
     - **A historical event log.** The events of an update that has ended
       and is not active, is not the replay base of an active journal and is
       not awaiting a replay. The item seals an event log only: no
       checkpoint, no state version and no other content.
     - **An obsolete plan.** A stored plan that is not active: not the
       current plan of a job, not awaiting approval, not queued or claimed
       for apply, and not usable for a new apply or replay (superseded,
       rejected, canceled, expired or the job ended without apply). An
       active plan is never obsolete and never qualifies.
     - **A job log.** A job log version attached only to a job log.
   - The proof refuses an item key whose use is missing, unknown, ambiguous
     or not one of these three, and it refuses a wrapper ID under which one
     item is permitted and another item, or another record, has a refused
     use (a mixed use). No record under the ID may protect state, secrets,
     an active plan, an installation or namespace data key, or any other
     material. A key kind alone is insufficient.
4. **Mark unreadable items and audit the loss.** On acceptance, the same
   transaction sets NEW column `unreadable_at_ms` on each item key under the
   wrapper ID (0 when readable) and writes one audit entry of kind `change`
   in the scope `@server` for each accepted ID. The entry holds the actor,
   the time, the source, the ID, the counts of item keys by proven use, the
   unreadable count, the blocker counts of the other families and each
   verified independently readable copy, and never key bytes. The unreadable
   mark exists only on `item_keys`, because only item keys can be accepted.
   A data key, installation data key, session key version or idempotency
   server key gets no mark and no unreadable count: it is a blocker count in
   the record, the preview and the answer. The unreadable mark is not
   `shredded_at_ms`: it records that the key is lost, changes no key, blob
   or wrapper ID and deletes nothing. It is not the exclusion mark of the
   change `key-encryption-key-rotation`. A read of a marked item returns an
   error that names the key ID and says that the key is lost. It never
   returns an empty value, an empty list or "not found". The normal lists
   keep the item with its metadata and an unreadable marker. When a server
   that holds the key verifies that the item opens, it clears the mark in an
   audited transaction; the accepted row stays as history.
5. **Prohibit replay and never treat loss as authorized deletion.** Any
   operation that would replay, apply, approve, rebuild or otherwise consume
   the content of an unreadable item is refused before it changes anything,
   with an error that names the key ID. This covers update journal replay, a
   plan apply or retry, a checkpoint rebuild and a job log replay. A lost
   key never authorizes a replay, and the unreadable mark never makes content
   empty or absent. Loss creates no redaction, shred, purge, tombstone or
   deletion ledger. No row, key or blob under the lost key is deleted, by
   this change or by a cleanup, scrub or acceptance path. Retention acts
   only through its own authorized redaction path and never because a key is
   lost. A request to delete or redact an unreadable item is not a way to
   accept the lost key.
6. **Required retained evidence needs an independently readable copy.** An
   item is required retained evidence when a live change record, incident
   record, retention rule or hold names it as evidence that the installation
   must keep readable. The proof of decision 3 reads each such requirement
   that names an item under the lost wrapper ID. Each required item needs an
   independently readable copy: a copy that opens without the lost key and
   whose digest matches the item, verified by the server with a key it holds
   or through the plain export path and recorded in NEW control table
   `retained_evidence_copies` (item ID, digest, location, actor, time). A
   copy that needs the lost key is not independent. When any required item
   has no verified copy, the whole ID stays blocked: the start and the
   restore refuse before any change, the answer names each item and says
   that an independently readable copy is missing, and the preview shows the
   blocker. An operator statement or a content label never replaces the
   copy. The table is a control table: a backup leaves it out and a restore
   keeps the live rows; on restore the server checks each copy against the
   restored item and blocks it when the digest disagrees.
7. **Preview counts, then a separate explicit selection per restore.**
   - **Preview.** `POST /api/dustpan/v1/restores` with `checkOnly` runs the
     restore checks and returns a preview restore ID, `previewActor` and
     `previewProofDigest`, with `missingKeys` that has one entry for each
     missing wrapper ID: the exact missing key ID, the counts of item keys by
     proven use (`events`, `plan`, `job-log`), the blocker counts and uses
     from all five families (`state`, `secrets`, `activePlan`, `dataKey`,
     `installationKey`, `unknown`, `mixed`), the required retained-evidence
     items without a copy, `acceptable` and `accepted`. Only item keys can
     be `acceptable`; other record families are blockers and have no
     unreadable count. The preview applies nothing. A restore without a
     selection ends failed with `restore.keys-missing` before maintenance
     mode and gives these counts.
   - **Preview binding and staleness.** The check-only restore row stores the
     caller principal ID in `previewActor`, the action `server:restore`, the
     backup ID, the target ID and `previewProofDigest`. The digest covers the
     complete proof: the wrapper IDs, each item's proven use, each blocker
     record and use, the item counts, each required retained-evidence
     requirement and verified copy, and the staged record and manifest bytes
     that the proof read. A selection uses a preview restore ID of the same
     caller principal, with the same action, for the same backup and target.
     Another caller's preview answers 409 `restore.preview-not-owner`. At the
     restore check and again in the swap transaction under the same lock and
     fence, the server recomputes the full proof and its digest. A different
     digest answers 409 `restore.preview-stale`, also when the counts stayed
     the same, for example a plan became active or a retained-evidence
     requirement appeared.
   - **Selection.** `acceptMissingKeys` is part of the durable input and
     holds exact missing wrapper IDs. `previewRestoreId` names the completed
     check-only restore for the same backup and target. The server refuses
     with `restore.preview-required` when no preview matches,
     `restore.preview-not-owner` for a preview of another caller,
     `restore.preview-stale` for a changed proof digest,
     `restore.key-not-missing` for an ID that is not missing,
     `restore.key-not-allowed` for an ID that fails the proof or a blocker,
     and `restore.retained-evidence-blocked` for a missing independent copy.
     A wildcard, a prefix and an inherited selection are refused. A
     selection from startup, from a row of `accepted_missing_keys` or from an
     earlier restore never counts.
   - **CLI.** `opendustpan restore --check-only` prints the preview restore ID
     and the counts and blockers for each missing key. The restore command
     takes `--preview-restore-id <preview restore ID>` and one or more
     `--accept-missing-key <key ID>`, and sends them as `previewRestoreId`
     and `acceptMissingKeys`. A selection without `--preview-restore-id`
     refuses with `restore.preview-required`.
   - **Apply.** On success, the swap transaction inserts the rows (source
     `restore`, restore ID, preview restore ID, actor, counts of item keys by
     proven use and blocker counts), writes one audit entry for each ID and
     marks each item key under the accepted ID unreadable. The answer lists
     the unreadable item keys and counts and the blocker counts, with no mark
     for another family. If one missing ID is not selected, or one selected
     ID has a blocker, the restore refuses before maintenance mode and
     changes nothing. An accepted restore does not open its items and does
     not authorize a replay. Every later restore needs its own preview and
     its own explicit selection.
8. **A record of another ID opens nothing.** The startup setting, the
   preview, the selection and the marks compare exact IDs. A row or a mark
   for one ID never covers another one. A prefix of an ID never matches.
9. **An installation that has two keys today.** After an upgrade it refuses
   to start, names the IDs and the blocking items, and starts with the
   exact setting only when the proof accepts. When the operator has both
   keys, a rotation moves the records and no acceptance is needed.
10. **Cost.** The start check groups the partial index `item_keys_wrapper`.
    It reads one index entry for each item key. The proof reads the item
    records and their references only for the IDs that are not held. The
    task measures it with 1,000,000 item keys on both dialects. When it
    takes more than 1 second, the query steps from one distinct ID to the
    next one through the index and counts only the IDs that are not held.
11. **Content is a first filter, not proof.** ADR 151 decision 1 will use
    item keys for checkpoints and for OpenTofu state. The kind of an item
    key cannot carry the limit: the key of a Pulumi update has the kind
    `state` today and seals events only, and the kind is part of the
    associated data of the wrapped key. A content label sits on the record
    itself and is not proof of the item's use. So the change has these
    layers:
    - NEW column `content` of `item_keys`, with `events`, `plan`,
      `job-log` or `state`. The code that makes the key sets it. `state`
      means that the key can seal state, also next to events. The column has
      no default and no `CHECK` on the values, in the way that ADR 154
      decision 16 treats a kind. The Go code checks the value before each
      write.
    - The sealer compares the content that the caller seals with the record,
      and refuses to seal state under a record that does not say `state`
      (NEW `ErrItemContent`). So a later change cannot seal state under an
      exempt key by mistake.
    - A named key is accepted only when each of its item keys has the
      content `events`, `plan` or `job-log` **and** the proof of decision 3
      proves each actual use. The content alone accepts nothing. `state`, an
      empty value, an unknown value and every record that protects secrets
      are refused at the start and at a restore.
    - **No conversion.** Before the first tag the baseline changes in place,
      so no stored row needs a conversion. A backup from before this column
      does not restore: its rows of `item_keys` have a missing field, and
      the reader refuses a row with a missing or an extra field with
      `ErrCorrupt`, as on main (`pkg/backup/portable_read.go`, function
      `portableRowValues`). A default for a missing field would let a person
      who can write to the target remove the field of a `state` record. The
      release notes and the docs page say to make a new backup after the
      upgrade.
    - **`state` is closed until its compare exists.** Until the change that
      first seals state, the sealer refuses to make a key with the content
      `state` and refuses each seal of state, with `ErrItemContent`. That
      change removes this refusal in the pull request that adds the compare.
      No state is sealed under an item key without the compare.
    - **A changed content or use in a backup.** Main does not authenticate a
      backup (issue #5708). A person who can write to the target can change
      `state` to `events` or make an active plan look obsolete and correct
      the digests. The proof of decision 3 reads the item records and their
      references, not the content label alone; the restore refuses when the
      records disagree with the claimed use. What each layer does:
      1. The restore compares the tables: an item whose checkpoint or state
         version is sealed with an item key needs a record with the content
         `state`; an active plan or an item referenced as active refuses
         acceptance; a plan must be proven obsolete. The change that first
         seals state adds the state compare, and the sealer refuses state
         until then.
      2. The content is bound for new keys that can seal state: the
         associated data of such a wrapped key has a label of its own, with
         the content in it. When the key is held, a record with a changed
         content does not open.
      3. The operator names the exact key for each start or restore, and the
         audit entry has the counts that the server read.
      4. **What stays open.** A person who changes the state rows, the
         references and the content together can make the preview count too
         few. That person gets no key and no plain value. The result is lost
         state, and the same person can cause it on main with a change or a
         delete of the backup. Issue #5708 is the place to close it.

## Structure

The rows have one writer: NEW `AcceptMissingKeys(ctx, tx, []AcceptedKey,
[]audit.Entry)` of the store, which the startup and the restore swap both
use. `AcceptedKey` has unexported fields, and its constructor checks the ID
and refuses a held one. The proof reads many tables, so no type can hold it.
It is one guard in the transaction of the writer, with a removal test. The
unreadable mark has one writer in the same transaction and exists only on
`item_keys`. The preview restore row binds the preview to its caller
principal, action, backup, target and proof digest; the restore check and the
swap transaction recompute that digest. No route clears a mark or authorizes
a replay. A read or replay path calls one function that checks the unreadable
mark before it opens content.

## Contract

- `DUSTPAN_ACCEPT_MISSING_KEYS`: 1 to 20 exact missing wrapper IDs, each 1
  to 256 printable ASCII characters with no space or comma, separated by
  commas. Allowed on each start while a key is lost. A stored row never
  replaces it.
- `GET /api/dustpan/v1/accepted-missing-keys`: action `server:restore` on
  the installation. The answer has the rows, at most 100 for a page:
  `wrapperId`, `source`, `restoreId`, `previewRestoreId`, `actor`, `at`
  (RFC 3339), `itemKeys` (accepted item keys only), counts of item keys by
  proven use, blocker counts by family and use, and `unreadable` (item key
  count only). No other family has an unreadable count.
- `POST /api/dustpan/v1/restores`: preview with `checkOnly` answers
  `previewRestoreId`, `previewActor`, `previewProofDigest` and
  `missingKeys`. A restore has `acceptMissingKeys` (exact missing wrapper
  IDs), `previewRestoreId` and no other selection. New answers: 400
  `restore.invalid-missing-key`, 400 `restore.key-not-missing`, 409
  `restore.key-not-allowed`, 409 `restore.preview-required`, 409
  `restore.preview-not-owner`, 409 `restore.preview-stale` and 409
  `restore.retained-evidence-blocked`.
- `GET /api/dustpan/v1/restores/{id}`: `previewRestoreId`, `previewActor`,
  `previewProofDigest`; `missingKeys`, at most 100 entries, with
  `wrapperId`, `itemKeys` by content (`events`, `plan`, `job-log`, `state`,
  `unknown`), `proven` counts of item keys by use (`events`, `plan`,
  `job-log`), `blockers` counts by family and use (`state`, `secrets`,
  `activePlan`, `dataKey`, `installationKey`, `unknown`, `mixed`,
  `retainedEvidence`), each with the number of records and the item IDs for
  a blocker, `acceptable` and `accepted`; `errorCode` `restore.keys-missing`
  or `restore.retained-evidence-blocked`. Only item keys can be `acceptable`
  and marked; every other family is a blocker count with no mark.
- Item lists carry `unreadable` and `unreadableKeyId` for an item key under
  an accepted lost key. A read or replay of the item returns 409 with the
  code `secret.key-lost-unreadable` and the key ID, never an empty value.
- `POST /api/dustpan/v1/restores/{id}` refuses a preview of another caller
  with `restore.preview-not-owner`, a preview of another backup or target
  with `restore.preview-required`, and any change to the complete proof
  digest, also with the same counts, with `restore.preview-stale`. No
  selection is inherited.
- CLI: `opendustpan restore --check-only` prints the preview restore ID and
  the counts and blockers for each missing key. `opendustpan restore
  --preview-restore-id <id> --accept-missing-key <key ID>`, one or more of
  the latter, is the only path for a selection.
- Sentinels: `ErrMissingKeyNotAccepted`, `ErrKeyNotMissing`, `ErrKeyNotAllowed`,
  `ErrPreviewRequired`, `ErrPreviewNotOwner`, `ErrPreviewStale`,
  `ErrRetainedEvidenceBlocked` and `ErrLostKeyUnreadable`. Each wraps
  `ErrWrapperMismatch` where main returns it. NEW `ErrItemContent` reports
  content that the record does not allow.

## Threat model

| Boundary | Threat | Guard | Test |
| --- | --- | --- | --- |
| Operator to server | An ID with control characters forges an audit entry | The setting, the handler and the service check each ID | A table of hostile IDs for each layer |
| Operator to server | A key that protects data, secrets, state or an installation key is given up | The proof reads all five families and refuses any other record; the writer repeats the guard in its transaction | A named ID before the call and inserted in the window; a named ID that wraps a data key, an installation data key, a session key or the idempotency key, at the start and at a restore; removal proof |
| Operator to server | An active plan or a state item is hidden by a content label | The proof reads the item records and refuses active plans and state; a kind or content alone accepts nothing | A content label `events` on an item with an active plan; an active plan marked obsolete but still current; a state item; an unknown content; removal proof |
| Backup to server | Mixed or unknown uses hide behind permitted items | The proof accepts an ID only when every record under it is one permitted use; one refused use blocks the whole ID | One wrapper ID with an event log and a state item; one event log and an active plan; an orphan or reference-less item key; removal proof |
| Operator to server | Loss is used as deletion or replay | No deletion path, no redaction, shred or purge; reads and replays refuse the unreadable mark | Delete, shred and purge attempts; a replay of an unreadable journal and an apply of an unreadable plan; rows, keys and blobs still exist; audit holds the loss |
| Backup to server | Required retained evidence is lost through the exception | Each live requirement is read; an independently readable copy must be verified without the lost key | A required item with no copy; a copy that needs the lost key; a copy with a wrong digest; a verified copy; removal proof |
| Operator to server | A startup or restore selection is inherited or made before counts | Each startup needs the exact setting; each restore needs a current preview ID and its own exact selection | A stored row without the setting; a selection with no preview; a preview of another caller; a stale preview; a selection from an earlier restore; removal proof for each compare |
| Operator to server | A change that leaves counts equal hides a new risk after the preview | The preview stores the caller principal, action, backup, target and a proof digest; the restore recomputes the full proof at check and in the swap transaction | A plan becomes active, a retained-evidence requirement appears, a verified copy is removed or a reference changes with the same counts; `restore.preview-stale`; preview by another principal; `restore.preview-not-owner`; removal proof for each compare |
| Operator to server | An unreadable mark is put on a non-item record or reported as an unreadable count | Only item keys can be accepted and marked; other families are blocker counts and never marked | A wrapper ID with a data key, installation data key, session key version or idempotency key; the answer has a blocker count and no mark; removal proof for the mark writer and the counts |
| Database to server | A row for one ID opens the start for another one | Exact compare | A row for an ID that is a prefix of the missing one |
| Backup to server | A changed `content` hides a lost state behind an accepted key | The compare with the state rows, the proof from references, the label of the wrapped key, the allowlist | `state` changed to `events` with correct digests, with the key held; an empty and an unknown content; a row with no content field; the change that first seals state adds the case with the key lost |
| Later code to server | Code seals state under an exempt key, or before the compare exists | The sealer compares the content, and refuses `state` until the compare exists | A seal of state under a record with `events`; a new key and a seal with the content `state` |
| Operator to server | An unreadable mark is cleared without the key | Clearing needs a held key and a proven open, in an audited transaction; no route clears it | A forged clear without a key; a clear with a wrong key; a clear without audit; removal proof |
| Backup to server | A backup brings a row of its own | The table is a control table | A backup with a table file of that name |
| Caller to API | A caller without the right reads the list or previews | The route and the service check the action | A caller without the action, with the denial entry |
