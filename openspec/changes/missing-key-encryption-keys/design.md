## Context

The start check of main does not read the item keys, and a restore refuses a backup with item keys of another key. This change makes the start check complete and gives one explicit way to go on without a lost key. It waits for the answers to Q-1 and Q-2 of the proposal.

## Decisions

1. **One list.** NEW control table `accepted_missing_keys` has one row for each wrapper ID: the ID (primary key), the source (`setting` or `restore`), the restore ID or the instance ID, the actor, the time and the number of item keys at that time. A backup leaves the table out, and a restore keeps the live rows. No row is ever deleted or changed by the server.
2. **The start check.** `startUp` reads the wrapper IDs of the item keys that are not shredded. It refuses each ID that the server does not hold and that has no row. The text names each ID (20 at most, and the count of the rest) with its number of item keys, and the setting. An ID that the server holds needs no row.
3. **The setting.** `DUSTPAN_ACCEPT_MISSING_KEYS` holds 1 to 20 wrapper IDs, each with 1 to 256 printable ASCII characters and no space or comma, separated by commas. The start checks all of them and then writes the missing rows and one audit entry for each row in one transaction. It refuses the whole start when one named ID is the ID of a held key, wraps a data key, an installation data key or an item key that decision 9 does not allow, or has no item key and no row. A named ID that has a row already changes nothing, so a second instance and a restart with the same setting work.
4. **The restore.** `acceptMissingKeys` is part of the durable input. The check step compares it with the staged records by the rules of decision 3. The swap transaction inserts the rows with the source `restore` and one audit entry for each. A row that exists already does not replace the choice in the request: each restore names its missing keys again, because the backup can hold more lost records than the live data.
5. **A record of another ID opens nothing.** The start check compares exact IDs. A row for one ID never covers another one.
6. **An installation that has two keys today.** After an upgrade it refuses to start, names the IDs, and starts with the setting. When the operator has both keys, a rotation moves the records and no row is needed.
7. **Cost.** The start check groups the partial index `item_keys_wrapper`. It reads one index entry for each item key. The compare of the content (decision 9) reads the rows of the IDs that are not held only. The task measures it with 1,000,000 item keys on both dialects. When it takes more than 1 second, the query steps from one distinct ID to the next one through the index and counts only the IDs that are not held.
8. **Reads.** A read of a history item under a missing key answers an error that names the key ID and says that the server does not hold the key.
9. **Only event logs, plans and job logs (the limit on state).** ADR 151 decision 1 will use item keys for checkpoints and for OpenTofu state. The kind of an item key cannot carry the limit: the key of a Pulumi update has the kind `state` today and seals events only, and the kind is part of the associated data of the wrapped key.
   - NEW column `content` of `item_keys`, with `events`, `plan`, `job-log` or `state`. The code that makes the key sets it. `state` means that the key can seal state, also next to events. The column has no default and no `CHECK` on the values, in the way that ADR 154 decision 16 treats a kind. The Go code checks the value before each write.
   - The sealer compares the content that the caller seals with the record, and refuses to seal state under a record that does not say `state` (NEW `ErrItemContent`). So a later change cannot seal state under an exempt key by mistake.
   - A named key is accepted only when each of its item keys has the content `events`, `plan` or `job-log`. This is an allowlist: `state`, an empty value and an unknown value are refused, at the start and at a restore. The answer shows them as not acceptable.
   - **No conversion.** Before the first tag the baseline changes in place, so no stored row needs a conversion. A backup from before this column does not restore: its rows of `item_keys` have a missing field, and the reader refuses a row with a missing or an extra field with `ErrCorrupt`, as on main (`pkg/backup/portable_read.go`, function `portableRowValues`). This is also the safe rule. A default for a missing field would let a person who can write to the target remove the field of a `state` record. The release notes and the docs page say to make a new backup after the upgrade.
   - **`state` is closed until its compare exists.** Until the change that first seals state, the sealer refuses to make a key with the content `state` and refuses each seal of state, with `ErrItemContent`. That change removes this refusal in the pull request that adds the compare of layer 1 below. So no state is sealed under an item key without the compare.
   - **A changed content in a backup.** Main does not authenticate a backup (issue #5708). A person who can write to the target can change `state` to `events` and correct the digests. When the key is lost, no cryptographic check of the item key can find this, because nothing opens the wrapped key. A binding of the content alone is therefore not enough. What each layer does:
     1. The restore compares the tables: an item whose checkpoint or state version is sealed with an item key needs a record with the content `state`. When they disagree, the restore refuses. This check needs no key. The change that first seals state adds it, and the sealer refuses state until then. Before that change, no record that the server made has the content `state`.
     2. The content is bound for new keys that can seal state: the associated data of such a wrapped key has a label of its own, with the content in it. The other keys keep the label of today, so each existing key opens. When the key is held, a record with a changed content does not open. It never opens with the wrong content.
     3. The operator must name the key, and the audit entry has the counts that the restore read.
     4. **What stays open.** A person who changes the state rows and the content together can make the preview count too few. That person gets no key and no plain value. The result is lost state, and the same person can cause it on main with a change or a delete of the backup. Issue #5708 is the place to close it.

## Structure

The rows have one writer: NEW `AcceptMissingKeys(ctx, tx, []AcceptedKey, []audit.Entry)` of the store, which the setting and the swap both use. `AcceptedKey` has unexported fields, and its constructor checks the ID and refuses a held one. The rule for data keys needs a read of the database, so no type can hold it. It is a guard in the transaction of the writer, with a removal test.

## Contract

- `GET /api/dustpan/v1/accepted-missing-keys`: action `server:restore` on the installation. The answer has the rows, at most 100 for a page: `wrapperId`, `source`, `restoreId`, `actor`, `at` (RFC 3339) and `itemKeys`.
- `POST /api/dustpan/v1/restores`: the field `acceptMissingKeys`. New answers: 400 `restore.invalid-missing-key` and 400 `restore.key-not-missing`.
- `GET /api/dustpan/v1/restores/{id}`: `missingKeys`, at most 100 entries, with `wrapperId`, `dataKeys`, `installationKeys`, `itemKeys` by content (`events`, `plan`, `job-log`, `state`, `unknown`), each with the number of marked records when the change `key-encryption-key-rotation` is on main, `acceptable` and `accepted`; `errorCode` `restore.keys-missing`.
- CLI: `opendustpan restore --accept-missing-key <key ID>`, more than one time.
- Sentinels: `ErrMissingKeyNotAccepted` and `ErrKeyNotMissing`. Each wraps `ErrWrapperMismatch` where main returns it. NEW `ErrItemContent` reports content that the record does not allow.

## Threat model

| Boundary | Threat | Guard | Test |
| --- | --- | --- | --- |
| Operator to server | An ID with control characters forges an audit entry | The setting, the handler and the service check each ID | A table of hostile IDs for each layer |
| Operator to server | A key that the server needs is given up | The writer reads the data keys in its transaction | A named ID that wraps a data key, at the start and at a restore |
| Database to server | A row for one ID opens the start for another one | Exact compare | A row for an ID that is a prefix of the missing one |
| Backup to server | A changed `content` hides a lost state behind an accepted key | The compare with the state rows, the label of the wrapped key, the allowlist (decision 9) | `state` changed to `events` with correct digests, with the key held; an empty and an unknown content; a row with no content field. The change that first seals state adds the case with the key lost |
| Later code to server | Code seals state under an exempt key, or before the compare exists | The sealer compares the content, and refuses `state` until the compare exists | A seal of state under a record with `events`; a new key and a seal with the content `state` |
| Backup to server | A backup brings a row of its own | The table is a control table | A backup with a table file of that name |
| Caller to API | A caller without the right reads the list | The route and the service check the action | A caller without the action, with the denial entry |
