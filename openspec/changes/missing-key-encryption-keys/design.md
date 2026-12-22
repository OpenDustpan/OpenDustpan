## Context

The start check of main does not read the item keys, and a restore refuses a backup with item keys of another key. This change makes the start check complete and gives one explicit way to go on without a lost key. It waits for the answer to Q-1 of the proposal.

## Decisions

1. **One list.** NEW control table `accepted_missing_keys` has one row for each wrapper ID: the ID (primary key), the source (`setting` or `restore`), the restore ID or the instance ID, the actor, the time and the number of item keys at that time. A backup leaves the table out, and a restore keeps the live rows. No row is ever deleted or changed by the server.
2. **The start check.** `startUp` reads the wrapper IDs of the item keys that are not shredded. It refuses each ID that the server does not hold and that has no row. The text names each ID (20 at most, and the count of the rest) with its number of item keys, and the setting. An ID that the server holds needs no row.
3. **The setting.** `DUSTPAN_ACCEPT_MISSING_KEYS` holds 1 to 20 wrapper IDs, each with 1 to 256 printable ASCII characters and no space or comma, separated by commas. The start checks all of them and then writes the missing rows and one audit entry for each row in one transaction. It refuses the whole start when one named ID is the ID of a held key, wraps a data key or an installation data key, or has no item key and no row. A named ID that has a row already changes nothing, so a second instance and a restart with the same setting work.
4. **The restore.** `acceptMissingKeys` is part of the durable input. The check step compares it with the staged records by the rules of decision 3. The swap transaction inserts the rows with the source `restore` and one audit entry for each. A row that exists already does not replace the choice in the request: each restore names its missing keys again, because the backup can hold more lost records than the live data.
5. **A record of another ID opens nothing.** The start check compares exact IDs. A row for one ID never covers another one.
6. **An installation that has two keys today.** After an upgrade it refuses to start, names the IDs, and starts with the setting. When the operator has both keys, a rotation moves the records and no row is needed.
7. **Cost.** The start check groups the partial index `item_keys_wrapper`. It reads one index entry for each item key. The task measures it with 1,000,000 item keys on both dialects. When it takes more than 1 second, the query steps from one distinct ID to the next one through the index and counts only the IDs that are not held.
8. **Reads.** A read of a history item under a missing key answers an error that names the key ID and says that the server does not hold the key.

## Structure

The rows have one writer: NEW `AcceptMissingKeys(ctx, tx, []AcceptedKey, []audit.Entry)` of the store, which the setting and the swap both use. `AcceptedKey` has unexported fields, and its constructor checks the ID and refuses a held one. The rule for data keys needs a read of the database, so no type can hold it. It is a guard in the transaction of the writer, with a removal test.

## Contract

- `GET /api/dustpan/v1/accepted-missing-keys`: action `server:restore` on the installation. The answer has the rows, at most 100 for a page: `wrapperId`, `source`, `restoreId`, `actor`, `at` (RFC 3339) and `itemKeys`.
- `POST /api/dustpan/v1/restores`: the field `acceptMissingKeys`. New answers: 400 `restore.invalid-missing-key` and 400 `restore.key-not-missing`.
- `GET /api/dustpan/v1/restores/{id}`: `missingKeys`, at most 100 entries, with `wrapperId`, `dataKeys`, `installationKeys`, `itemKeys` by kind, `acceptable` and `accepted`; `errorCode` `restore.keys-missing`.
- CLI: `opendustpan restore --accept-missing-key <key ID>`, more than one time.
- Sentinels: `ErrMissingKeyNotAccepted` and `ErrKeyNotMissing`. Each wraps `ErrWrapperMismatch` where main returns it.

## Threat model

| Boundary | Threat | Guard | Test |
| --- | --- | --- | --- |
| Operator to server | An ID with control characters forges an audit entry | The setting, the handler and the service check each ID | A table of hostile IDs for each layer |
| Operator to server | A key that the server needs is given up | The writer reads the data keys in its transaction | A named ID that wraps a data key, at the start and at a restore |
| Database to server | A row for one ID opens the start for another one | Exact compare | A row for an ID that is a prefix of the missing one |
| Backup to server | A backup brings a row of its own | The table is a control table | A backup with a table file of that name |
| Caller to API | A caller without the right reads the list | The route and the service check the action | A caller without the action, with the denial entry |
