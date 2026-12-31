## ADDED Requirements

### Requirement: Start a rotation

When a rotation starts, the server SHALL store one rotation in state started with the old and the new wrapper ID, and SHALL write one audit entry of kind change in the scope `@server` in the same transaction.

#### Scenario: Start with two held keys
- **WHEN** The caller starts a rotation with a wrapper for the old key and a wrapper for the new key, and the latest check of all records is clean.
- **THEN** The store holds one rotation in state started, and the audit scope `@server` holds one entry with the actor, the time and both wrapper IDs, and no key bytes. The durable operation of the first pass exists in the same transaction.

#### Scenario: Stop around the commit of the start
- **WHEN** The process stops before the commit of the start, or directly after it.
- **THEN** Before: the store holds no rotation and no operation. After: it holds both, and a worker of any instance claims the operation with no call of a person.

#### Scenario: Refuse a second active rotation
- **WHEN** A rotation is active and the caller starts another.
- **THEN** The start fails with NEW `ErrRotationActive` and the store holds one active rotation.

#### Scenario: Refuse equal or unusable keys
- **WHEN** The two wrapper IDs are equal, or a wrapper is nil.
- **THEN** The start fails, no row is written and no audit entry is written.

#### Scenario: Refuse a third wrapper ID
- **WHEN** A record of one of the five families holds a wrapper ID that is neither the old nor the new ID.
- **THEN** The start fails with the family and the count, and writes no row.

#### Scenario: Refuse while a backup runs
- **WHEN** A backup runs and the caller starts a rotation.
- **THEN** The start fails with NEW `ErrBackupRunning` (409 `key-rotation.backup-running`) and writes no row.

#### Scenario: Refuse while a restore runs
- **WHEN** A restore is checking or applying and the caller starts a rotation.
- **THEN** The start fails with NEW `ErrRestoreRunning` (409 `key-rotation.restore-running`) and writes no row.

#### Scenario: Start and restore start at the same time
- **WHEN** A rotation start and a restore start run at the same time.
- **THEN** One of the two commits, and the other one sees it and is refused.

#### Scenario: Refuse after a wait for a long write
- **WHEN** A write that made an item key holds its transaction for longer than the lock wait of 5 seconds and the caller starts or finishes a rotation.
- **THEN** The call fails with NEW `ErrRotationBusy` (409 `key-rotation.writes-running`) and changes nothing, on SQLite and on PostgreSQL. It does not fail with the 503 of a database that does not answer.

#### Scenario: Fail closed on audit write
- **WHEN** The audit write of the start fails.
- **THEN** The start fails and the store holds no new rotation.

### Requirement: Check every record before the start

The server SHALL open every wrapped record of the five families in a durable check that changes no record, and SHALL refuse a start unless a check with no finding succeeded for the same two wrapper IDs and the same generation in the last 24 hours.

#### Scenario: Start with no check
- **WHEN** No check succeeded, or the last one is older than 24 hours, has another pair of wrapper IDs or has another generation.
- **THEN** The start fails with 409 `key-rotation.check-needed` and writes no row.

#### Scenario: Check lists each unreadable record
- **WHEN** Two records of different families do not open and the check runs.
- **THEN** The check reads all records to the end and lists both, with the family, the ID, the wrapper ID and the cause, and no key bytes. A start fails with 409 `key-rotation.records-unreadable` and the list.

#### Scenario: Check again after an exclusion
- **WHEN** The administrator excludes each listed record and runs the check again.
- **THEN** The check has no finding, shows the count of the marked records apart, and a start works.

#### Scenario: More findings than the limit
- **WHEN** 1,500 records do not open.
- **THEN** The check lists 1,000 of them and the count 1,500. After the exclusion of these, the next check lists the other 500.

#### Scenario: Storage error during a check
- **WHEN** The blob store or the database does not answer during a check.
- **THEN** The check lists no finding for that record and repeats the step. A check that cannot read the storage ends `failed`, and no start uses it.

#### Scenario: Worker stops during a check
- **WHEN** The worker of a check stops after some batches.
- **THEN** Another worker goes on at the stored cursor, and each record has at most one finding.

#### Scenario: Worker without both keys
- **WHEN** A worker that holds one of the two keys claims a check, or claims a pass while an unmarked record holds the old ID.
- **THEN** It releases the claim, counts no failure, writes no finding, and a worker with both keys runs the operation.

### Requirement: Exclude an unreadable record

The site administrator SHALL be able to mark named records that the server proves unreadable at the time of the call, before a rotation and during one. An exclusion SHALL delete nothing and SHALL change no key, blob or wrapper ID. It is a decision of the lead (2026-12-21), not of the owner.

#### Scenario: Exclude a record
- **WHEN** The site administrator, with a fresh step and a reason, names a record whose blob is absent or whose complete bytes the held key of its wrapper ID refuses.
- **THEN** The record has the mark and keeps its row, its blob and its wrapper ID, each count shows it apart, and one audit entry for each record holds the family, the ID, the wrapper ID, the cause and the reason. The answer says to keep the old key while a marked record, or a backup that names the old ID, exists.

#### Scenario: Refuse a readable record
- **WHEN** One of the named records opens with a held key.
- **THEN** The call fails with 409 `key-exclusion.readable`, names that record, and marks none of the named records.

#### Scenario: Refuse on a storage error
- **WHEN** The read of a record ends with a timeout, a canceled context, an access refusal, or an error that the server does not know.
- **THEN** The call fails with 503 `key-exclusion.storage` and marks nothing.

#### Scenario: Refuse with the wrong blob store
- **WHEN** The blob of a record is absent, and the store does not give the correct bytes of another blob that the database names, or the database names no other blob.
- **THEN** The call fails with 503 `key-exclusion.storage` and marks nothing.

#### Scenario: Refuse a record whose key is not held
- **WHEN** The process does not hold the key of the stored wrapper ID.
- **THEN** The call fails with 409 `key-exclusion.key-not-held` and marks nothing.

#### Scenario: Refuse a session key in use
- **WHEN** A named record is a session key version that is not retired.
- **THEN** The call fails with 409 `key-exclusion.session-key-in-use` and names the rotation of the session keys with `retireAll`. After that rotation the exclusion of the retired version works.

#### Scenario: Names only
- **WHEN** The body holds no record, more than 100, an unknown family, the idempotency key, an ID that is not in the form of the family, a wildcard, no reason, or a reason with a control character.
- **THEN** The answer is 400 and nothing is marked.

#### Scenario: Caller without the right
- **WHEN** A caller without the action, or without a fresh step, excludes a record, at the route and at the service.
- **THEN** The call is refused, one denial entry is written, and nothing changes.

#### Scenario: Record changes during the call
- **WHEN** A rewrap, a shred, a start or a finish commits after the proof and before the transaction of the exclusion.
- **THEN** The call fails with 409 `key-exclusion.changed` and marks nothing.

#### Scenario: Exclusion during a rotation
- **WHEN** A record breaks after the start, a pass ends `failed`, and the administrator excludes the record and resumes.
- **THEN** The new pass succeeds, the finish succeeds, and its answer and its audit entry hold the count of the marked records and their wrapper ID.

#### Scenario: Server start after the finish with a marked record
- **WHEN** The rotation A to B is finished and a marked record still holds A.
- **THEN** A server with B alone starts, a server with A alone does not, and a second rotation from B to C starts and finishes with the A record untouched.

#### Scenario: Marked record opens again during a rotation
- **WHEN** The blob of a marked record under the old ID comes back and a pass runs.
- **THEN** The pass wraps the record again, clears the mark in the same transaction, and writes one audit entry that names the rotation.

#### Scenario: Marked record and a storage error in a pass
- **WHEN** The blob store does not answer for a marked record.
- **THEN** The step fails and repeats, and the pass does not succeed without an answer for that record.

#### Scenario: Marked record opens again after the finish
- **WHEN** The blob comes back after the finish, and the administrator starts the server with the keys (A, B).
- **THEN** The server starts (row 12), and a check and a new rotation move the record and clear its mark.

#### Scenario: Backup with a marked item key
- **WHEN** A backup runs after the finish, with three marked item keys of obsolete plans: the blob of one is absent, the blob of one does not match the size or the MD5 of its record, and the blob of one matches its record and does not open.
- **THEN** The backup succeeds under the narrow owner-approved exception of 31 December 2026, copies the blob that matches its record, names the other two item keys in its manifest, lists the ID of the old key in `wrapperIds`, writes one audit entry for the loss, marks the two items unreadable, and deletes nothing.

#### Scenario: Restore with marked item keys and both keys
- **WHEN** That backup is restored on a server that holds both keys, after a check-only preview of the counts and with a separate explicit selection of each exact item key ID whose blob is missing or damaged.
- **THEN** The restore succeeds, the answer and the audit log give the number of the marked records and name all three, and the audit names the selected lost key IDs. The two item keys that the manifest names keep the mark and a read or replay refuses them. The third one has no mark after the restore, and the next check lists it.

#### Scenario: Restore with marked item keys and no selection
- **WHEN** That backup is restored on a server that holds both keys, and the restore request does not preview and select the exact item key ID whose blob is missing.
- **THEN** The restore refuses before maintenance mode, the preview gives the counts, the live data stays the same, and a denial entry exists.

#### Scenario: Restore with marked records and without the old key
- **WHEN** That backup is restored on a server with the new key alone, and the request accepts no missing key.
- **THEN** The restore refuses before maintenance mode, names the ID of the old key, and the live data stays the same.

#### Scenario: Preview of a restore with marked records
- **WHEN** A check-only restore reads that backup.
- **THEN** The answer gives the number of the marked records for each family, wrapper ID and content and names them, and nothing changes.

#### Scenario: Lost key blob with a state item, a secret or an active plan
- **WHEN** The missing or damaged key blob belongs to a marked item key that protects state, a secret, an active plan, an installation or namespace data key, unknown material or a mixed use.
- **THEN** A backup stops at that blob and a restore refuses before maintenance mode, also when the manifest names the item key and the request selects it. A key kind or content label alone does not pass.

#### Scenario: Required retained evidence blocks the lost key blob
- **WHEN** The marked item key with a missing or damaged key blob is required retained evidence, and no independently readable copy is verified without the lost key.
- **THEN** The exception stays blocked with an error that names the item, a backup does not drop it, and a restore refuses before maintenance mode.

#### Scenario: Loss of a key blob is not deletion
- **WHEN** The narrow exception accepts a missing or damaged key blob at a backup or a restore.
- **THEN** No redaction, shred, purge, tombstone or deletion ledger is written, the item row and its metadata stay, and a read or replay of the unreadable item fails with an error that names the lost key ID.

#### Scenario: Forged mark on a data key
- **WHEN** A person who can write to the backup target sets the mark on a good data key and corrects each digest of the backup.
- **THEN** A server without the key of that record refuses the restore. A server with it restores the backup, the record has no mark, and a later start without that key is refused.

#### Scenario: Forged mark on an item key
- **WHEN** A person who can write to the backup target sets the mark on a good item key whose blob is in the backup, a server with both keys restores the backup, and a server with the new key alone starts.
- **THEN** The record has no mark, and the start writes the warning with the ID of the old key and counts this item key.

#### Scenario: Missing blob with another content
- **WHEN** The blob of a marked item key is missing or does not match its record, and the item key protects state, secrets, an active plan, an installation or namespace data key, has an empty or unknown content, or has unknown or mixed uses
- **THEN** A backup stops at that blob, and a restore refuses before maintenance mode, also when the manifest names the item key and the request selects it.

#### Scenario: Missing blob without a mark
- **WHEN** The blob of an item key without a mark is missing or does not match its record.
- **THEN** A backup stops at that blob, as on main.

#### Scenario: Read of a marked record
- **WHEN** A person or a tool reads a value under a marked data key or installation data key, or the content of an item with a marked item key, before or after a restore.
- **THEN** The server tries the record first. When it does not open, the answer is an error with the code `secret.record-excluded`. It is never an empty value, an empty list or "not found", and the server makes no new data key for that scope.

#### Scenario: Cookie of a marked session key version
- **WHEN** A request has a cookie under a retired version that has the mark.
- **THEN** The answer is the same as for each retired version on main, and the person signs in again.

#### Scenario: Manifest and record disagree
- **WHEN** The manifest names an item key whose staged record has no mark, or a marked record has no blob and the manifest does not name it, or the manifest names another kind of blob.
- **THEN** The restore refuses before maintenance mode and the live data stays the same.

#### Scenario: Restore of a backup from before the exclusion
- **WHEN** A backup from before the exclusion is restored.
- **THEN** The restore needs the key A, and the restored record has no mark and counts again.

#### Scenario: Damaged idempotency key
- **WHEN** The idempotency key names a held ID and does not open, and a request with an `Idempotency-Key` arrives, in any state of a rotation.
- **THEN** The server replaces the key as on main, under the write fence, and no exclusion is needed.

### Requirement: Instance wrapper IDs

Each process SHALL write the wrapper IDs that it holds in the same transaction as its instance row. The start SHALL refuse while an instance row lacks one of the two IDs of the rotation, and the finish SHALL refuse while one lacks the new ID.

#### Scenario: Register the IDs of a plain wrapper
- **WHEN** A process with a plain wrapper writes its instance row.
- **THEN** The row has one wrapper ID.

#### Scenario: Register the IDs of a rotating wrapper
- **WHEN** A process with a `Rotating` wrapper writes its instance row.
- **THEN** The row has both wrapper IDs.

#### Scenario: Refuse start while an instance lacks a key
- **WHEN** An instance row holds one ID only and the caller starts a rotation.
- **THEN** The start fails with the NEW error `ErrInstanceLacksKey` (409 `key-rotation.instance-lacks-key`), the answer names the instance ID, and no row is written.

#### Scenario: A refused process leaves no instance row
- **WHEN** The start-up checks of the table refuse a process.
- **THEN** The process wrote no instance row, because `registerInstance` runs after the checks.

#### Scenario: Registration after a start and a finish
- **WHEN** A process with the old key alone passes the start checks at generation 0, stalls while a rotation starts and finishes, and then registers.
- **THEN** The registration fails with `ErrRotationFence` and writes no row, and the repeated start checks refuse the process.

#### Scenario: An instance row is no guard
- **WHEN** The row of a live process with the old key alone is missing, because an administrator deleted it or because another process with the same ID stopped, and a rotation starts and finishes.
- **THEN** Each later write of a wrapped key by that process fails with `ErrRotationFence`.

#### Scenario: Refuse finish while an instance lacks a key
- **WHEN** The rewrap is complete and an instance row lacks the new ID.
- **THEN** The finish fails with the NEW error `ErrInstanceLacksKey` and the rotation stays started.

#### Scenario: A stale row is removed by an administrator
- **WHEN** The row of a process that is gone blocks the start and the administrator deletes it with `DELETE /api/server/instances/{id}`.
- **THEN** The next start does not count that row.

### Requirement: Reads and writes during a rotation

While a rotation is active, the server SHALL open each directly wrapped record under the key that its stored wrapper ID names, with no trial of another key. A process that holds both keys SHALL wrap under the old key until a rotation is stored, and under the new key after.

#### Scenario: Process with both keys before any rotation wraps under the old key
- **WHEN** A process holds a `Rotating` wrapper, no rotation row exists, and a write creates a data key.
- **THEN** The new record holds the old wrapper ID, and a process that holds the old key alone opens it.

#### Scenario: Write after the start wraps under the new key
- **WHEN** A write creates a data key, an installation data key, an item key, a session key version or the idempotency key while a rotation is started.
- **THEN** The new record holds the new wrapper ID and the rewrap skips it.

#### Scenario: Write fence refuses a stale generation
- **WHEN** A write wrapped a record under generation 0, and a start commits (generation 1) before the write transaction commits.
- **THEN** The write fails once with NEW `ErrRotationFence`, writes nothing, and the service wraps again under the new key and writes again.

#### Scenario: Fence with no rotation row
- **WHEN** No rotation row exists, or the latest row is finished, and a stamped write meets a start and a finish between its wrap and its commit.
- **THEN** The singleton row exists in both cases, the write sees generation 2 and fails with `ErrRotationFence`, and no record holds the old ID after the finish count.

#### Scenario: PostgreSQL writer holds its fence read across start and finish
- **WHEN** A PostgreSQL writer holds its `FOR SHARE` read of the singleton row, a start runs, and the writer then commits.
- **THEN** The start waits for the writer, and a writer that read the row before a start and a finish and commits after both fails with `ErrRotationFence`.

#### Scenario: Concurrent instance write or backup begin against a start
- **WHEN** An instance row write or a backup begin runs at the same time as a start.
- **THEN** Either the start reads that row or that backup and refuses, or the write or the begin waits for the start and fails its own check. No start commits next to a row or a backup that it did not read.

#### Scenario: Fence after a finish
- **WHEN** A rotation A to B is finished, and a caller of the store with a plain A wrapper writes a record of any of the five families, or resets the idempotency key.
- **THEN** The store refuses the write with `ErrRotationFence` and keeps the stored records. A write under B, and a write of a pair (C, D) under C, succeed.

#### Scenario: Fence after two finished rotations
- **WHEN** The rotations A to B and B to C are finished.
- **THEN** The store refuses a write under A and a write under B.

#### Scenario: Fence after a rotation back
- **WHEN** The rotations A to B and B to A are finished.
- **THEN** The store takes a write under A and refuses a write under B.

#### Scenario: The label comes from the wrap
- **WHEN** A record is wrapped while a start commits.
- **THEN** The stored wrapper ID is the ID of the key that wrapped it, because the ciphertext, the ID and the generation come from one call. `ID()` of a `Rotating` is empty, and the store refuses a record with an empty wrapper ID.

#### Scenario: Wrap inside a transaction
- **WHEN** A write makes an item key or the idempotency key inside an open store transaction.
- **THEN** The rotation state comes from the same transaction, and no second connection and no second lock of the store is taken. A test with a pool of one connection ends, and a test with a waiting writer on SQLite ends.

#### Scenario: Finished rotation of another pair
- **WHEN** The latest rotation A to B is finished, the stored IDs are {C}, and a process with `Rotating` (C, D) writes a record.
- **THEN** The record holds the ID of C, and a start of the rotation C to D works.

#### Scenario: Wrap fails closed on a state read error
- **WHEN** The read of the rotation state fails during `Wrap`.
- **THEN** `Wrap` returns the error, wraps nothing, and does not fall back to the old key.

#### Scenario: Wrap fails closed on an unheld new key
- **WHEN** The latest row is started and names a new wrapper ID that the process does not hold.
- **THEN** `Wrap` returns `ErrWrapperMismatch` and wraps nothing.

#### Scenario: Start between the two reads of Wrap
- **WHEN** A start commits between the read of the singleton row and the read of the rotation row.
- **THEN** `Wrap` reads both rows in one statement, so it sees a consistent pair. A write that carries a stamp of the old generation fails the fence and the service wraps again.

#### Scenario: Page cursors work while both keys are staged
- **WHEN** A list route seals a page cursor and opens it while the process holds a `Rotating` wrapper.
- **THEN** The cursor carries the wrapper ID, opens by that ID, and the list continues. The list handlers hold the narrow port `secret.CursorSealer` (seal and open only) and never a `secret.Wrapper`. The open checks the input, the length byte, the ID against the held IDs, and the ciphertext, in that order, and the ID is part of the AAD.

#### Scenario: Hostile page cursor
- **WHEN** A cursor is empty, has a length byte of 0 or beyond the buffer, holds an ID that is not held, an ID that is a prefix of a held ID, an ID with CR and LF, an empty or a truncated ciphertext, another AAD, or the ID of the other held key.
- **THEN** Each one fails with the invalid cursor answer and one constant error text that holds no byte of the input.

#### Scenario: Cursor of the old key after finish
- **WHEN** A cursor was sealed under the old key and the rotation is finished.
- **THEN** The open fails with the invalid cursor answer and the caller lists again.

#### Scenario: Read during rotation
- **WHEN** A tool reads a secret or an item, a person uses a console session, or a write uses the idempotency key, while a rotation is active.
- **THEN** The read returns the plain value with no error, whether the record holds the old or the new wrapper ID.

#### Scenario: Read of an item key during the delete of its old blob
- **WHEN** A reader reads the record of an item key, and the rewrap commits the new record and deletes the old blob before the reader reads the blob.
- **THEN** The reader reads the record again, opens the new blob and returns the plain value.

#### Scenario: Unwrap by the stored ID
- **WHEN** A record holds the old wrapper ID and the process holds both keys.
- **THEN** The open uses the old key only, and the open of a record that holds a third ID fails with `ErrDecrypt` with no attempt under a held key.

#### Scenario: Refuse a third key
- **WHEN** A record holds a wrapper ID that is neither the old nor the new ID.
- **THEN** The read fails with a decrypt error, and the start of a rotation refuses it.

### Requirement: Rewrap and resume

When the operation runs, the server SHALL wrap each data key, installation data key, item key, session key version and the idempotency server key again under the new key, in batches, and SHALL change no key value and no content. The operation SHALL only move forward: start, resume, finish.

#### Scenario: Rewrap all families
- **WHEN** The operation runs to its end.
- **THEN** No record of the five families holds the old wrapper ID, each record keeps its scope or stable ID, and each ciphertext of user data still opens to the same plain value.

#### Scenario: Resume after a stop
- **WHEN** The process stops after some batches and a new claim runs the operation.
- **THEN** The step starts its walk again, the operation completes, and each record holds the new wrapper ID once.

#### Scenario: Resume after a terminal operation
- **WHEN** The operation of the last pass is `failed`, `canceled` or `succeeded`, and a caller resumes.
- **THEN** One transaction writes a new operation for the next pass and one audit entry, and the pass reads all five families again. Two resumes at one time give one new pass.

#### Scenario: Resume while a pass runs
- **WHEN** The operation of the last pass is pending or running and a caller resumes.
- **THEN** The answer is 409 `key-rotation.claimed` and no new operation exists.

#### Scenario: Resume finds a late old-ID record
- **WHEN** A pass ends and a record holds the old ID.
- **THEN** The next pass moves it, and finish refuses until no record holds the old ID.

#### Scenario: Batch of an earlier rotation
- **WHEN** A holder stalls in a batch, its claim expires, the rotation finishes and another one starts, and the batch then commits.
- **THEN** The store changes no record and returns `ErrRotationFence` or `durable.ErrClaimLost`.

#### Scenario: Replay a batch
- **WHEN** A batch runs again over records that already hold the new ID.
- **THEN** The batch changes no record.

#### Scenario: Record a failed batch record
- **WHEN** A record is proven unreadable and has no mark.
- **THEN** The pass goes on with the other records and ends `failed` with the list, one audit entry of outcome `failure` holds the family and the scope or stable ID, the log holds the same fields and no key bytes, and a new pass that fails again writes a new entry.

#### Scenario: Item key shredded during rewrap
- **WHEN** A shred of an item key commits between the read and the write of its rewrap.
- **THEN** The rewrap deletes the new blob, writes no pending delete and the record stays shredded.

#### Scenario: Session key versions
- **WHEN** The rewrap runs over a ring with a version that seals, an older version and a retired version.
- **THEN** Each row holds the new wrapper ID, and its ID and its times are the same. A cookie from before the rewrap still opens, on an instance that ran through the rewrap and on an instance that started after it.

#### Scenario: Namespace fence of a batch
- **WHEN** A batch of data keys or item keys runs with a fence that is older than the failover version of the namespace.
- **THEN** The store changes no record and returns `namespace.ErrFenced`, and the batch reads the namespace again and repeats.

#### Scenario: Namespace with another primary installation
- **WHEN** The primary installation of a namespace is another installation, and this database holds its wrapped records.
- **THEN** The rewrap wraps them too.

#### Scenario: Maintenance mode
- **WHEN** Maintenance mode is on while the operation runs.
- **THEN** No batch writes, the operation does not fail, and it goes on after maintenance mode ends.

#### Scenario: Keep replay records
- **WHEN** The rewrap replaces the idempotency server key.
- **THEN** The replay records stay and replay as before.

### Requirement: Durable pending blob deletes

The rewrap of an item key SHALL write one pending delete for the old blob in the same transaction as the record, and SHALL delete the old blob only after that commit.

#### Scenario: Crash between the commit and the blob delete
- **WHEN** The process stops after the commit of the record and before the delete of the old blob.
- **THEN** One pending delete remains, the next pass deletes the blob and the row, and a delete of a blob that is gone counts as done.

#### Scenario: Finish refuses with a pending delete
- **WHEN** The count of old IDs is zero and one pending delete remains.
- **THEN** The finish fails with the NEW error `ErrRotationIncomplete` (409 `key-rotation.incomplete`) and the rotation stays started.

### Requirement: Finish

The server SHALL finish a rotation only when the last pass succeeded, no record of the five families holds the old ID except a marked one, no pending delete remains and each instance row holds the new ID, all read in the transaction that sets the state.

#### Scenario: Finish with a full count
- **WHEN** The caller finishes after the last batch.
- **THEN** The state is finished, one audit entry and the answer hold the counts and the count of the marked records, and the old wrapper ID is refused at start and by the store.

#### Scenario: Finish with one old record left in a family
- **WHEN** One record of a family still holds the old ID.
- **THEN** The finish fails with the NEW error `ErrRotationIncomplete` and names the counts of each family.

#### Scenario: Finish races with an old-ID write
- **WHEN** A write of an old-ID record runs while the finish transaction runs.
- **THEN** The write fails with `ErrRotationFence`, or the finish counts the record and fails. No record holds the old ID after a committed finish.

#### Scenario: Finish a finished rotation
- **WHEN** The caller finishes or resumes a rotation that is finished.
- **THEN** The answer is 409 `key-rotation.not-active` and nothing changes.

#### Scenario: No abort
- **WHEN** A rotation is started.
- **THEN** The server has no route, command, code or audit action that cancels it. To go back to the old key, the operator finishes, then starts a rotation in the other direction.

### Requirement: Start-up with a rotation

The server SHALL decide at start-up from the latest rotation row, the wrapper of the process and the stored wrapper IDs, by the table of the scenario "Each row of the table".

#### Scenario: Each row of the table
- **WHEN** The server starts with the wrapper and the store of one row. S is the set of stored IDs of the five families. A marked record counts in the rows 11 and 12 only. An item key record under an ID that the process does not hold does not count, as on main, except in the rows 5 and 5a. P is the ID of a plain wrapper, O and N the IDs of a `Rotating` wrapper, R the latest row. A wrapper ID is retired when the latest rotation that names it is finished and names it as the old ID.
- **THEN** The result is the result of that row of the table below, and the NEW test `TestStartUpMatrix` has one case for each of the 15 rows and for each of the five families. For the item keys, the case of an ID that the process does not hold starts the server in the rows 2, 4, 8, 10 and 14, unless another record or a retired P refuses it.

| # | Row R | Wrapper | Stored IDs S | Result |
| --- | --- | --- | --- | --- |
| 1 | none | plain P | empty or {P} | start |
| 2 | none | plain P | an ID other than P | refuse, `ErrWrapperMismatch` |
| 3 | none | Rotating (O, N) | inside {O, N} | start |
| 4 | none | Rotating (O, N) | an ID outside {O, N} | refuse, `ErrWrapperMismatch` |
| 5 | started | plain P | P is not R.new, or an ID other than P | refuse, `ErrRotationActive` |
| 5a | started | plain P, P is R.new | empty or {P} | start |
| 6 | started | Rotating with {O, N} not equal to {R.old, R.new} | any | refuse, `ErrRotationActive` |
| 7 | started | Rotating (R.old, R.new) | inside {O, N} | start |
| 8 | started | Rotating (R.old, R.new) | an ID outside {O, N} | refuse, `ErrWrapperMismatch` |
| 9 | finished | plain P, P not retired | empty or {P} | start |
| 10 | finished | plain P | P is retired, or an ID other than P | refuse, `ErrWrapperMismatch` |
| 11 | finished | Rotating with O retired | inside {O, N} and holds no O | refuse, `ErrOldKeyHeld` |
| 12 | finished | Rotating with O retired and N equal to R.new | inside {O, N} and holds O | start |
| 13 | finished | Rotating with O not retired | inside {O, N} | start |
| 14 | finished | Rotating | an ID outside {O, N}, or O is retired, N is not R.new and S holds O | refuse, `ErrWrapperMismatch` |

#### Scenario: Restore of a backup from before the rotation
- **WHEN** The rotation A to B is finished and an operator restores a backup made before it. A plain B server and a `Rotating` (A, B) cannot run the restore (the key check refuses, and row 11 refuses the start). The operator starts `Rotating` (B, A) (row 13), calls `POST /api/dustpan/v1/restores`, restarts with `Rotating` (A, B) (row 12), runs a new rotation A to B, finishes it and restarts with the new key alone.
- **THEN** Each step works, the restored data holds A IDs from the backup and B IDs from the new session key version, the restore key check holds every wrapper ID of the manifest through `secret.Holds`, and the docs page gives the steps and the variables of each process. The test and the e2e step use the real restore route, not a fixture load.

#### Scenario: Old key lost after the last record moved
- **WHEN** A rotation A to B is started, no unmarked record of the five families holds A, the last pass did not end, and the server starts with B alone.
- **THEN** The server starts, a resume runs a pass that succeeds, the finish succeeds, and each unmarked record opens.

#### Scenario: Old key lost with records left
- **WHEN** A rotation A to B is started, one unmarked record of any of the five families holds A, also when it is only an item key, and the server starts with B alone.
- **THEN** The start fails with `ErrRotationActive`, and the text gives the ID of A and the number of records for each family. The only way out is the narrow owner-approved exception of the change `missing-key-encryption-keys`: the exact lost key ID in the startup configuration, only proven historical event logs, obsolete plans or job logs, never state, secrets, an active plan, installation or namespace data keys, unknown material or mixed uses, an independently readable copy for required retained evidence, an audit, unreadable marks, no replay and no deletion.

#### Scenario: Old key lost with an active plan left
- **WHEN** A rotation A to B is started, an item key under A protects an active plan or a state item, and the operator names A in the startup configuration
- **THEN** The start fails, names the blocking use, and no record, mark or replay is allowed

#### Scenario: Restored item keys under the old key
- **WHEN** A backup from before the rotation A to B is restored, only item keys hold A, and the server starts with B alone.
- **THEN** The server starts, writes one warning with the ID of A and the number of its item keys, and `GET /key-rotations` gives the same number.

#### Scenario: Backup that names two old keys
- **WHEN** A kept backup names A and B, and a rotation B to C starts.
- **THEN** The start succeeds, and its answer and its audit entry name that backup. After the finish, a server of this installation refuses to restore it. A new empty installation with `Rotating` (A, B) restores it, rotates A to B, and its next backup restores on the first installation with `Rotating` (C, B).

#### Scenario: Back to the first installation with a marked record
- **WHEN** The new installation of the scenario before has a marked record under A, runs a second rotation B to C, and makes a backup with C alone.
- **THEN** The backup names A and C. The first installation starts with the C key as the old key and the A key as the current key, restores it, starts with the A key as the old key and the C key as the current key, marks the record again after a check, and starts with C alone.

#### Scenario: Order of the two variables at a restore of an old backup
- **WHEN** The rotation A to B is finished, the stored data holds B alone, and the server starts with `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` set to the A key and `DUSTPAN_KEY_ENCRYPTION_KEY` set to the B key.
- **THEN** The start fails with `ErrOldKeyHeld` (row 11). With the two values the other way round, the server starts (row 13), writes under B and can restore the backup.

#### Scenario: Damaged session key in use
- **WHEN** A session key version that is not retired does not open.
- **THEN** A new start of a server fails and names the version, as on main. On an instance that loaded the version before, a rotation of the session keys with `retireAll` succeeds, and the next start works.

#### Scenario: Old key held after finish
- **WHEN** The rotation is finished, the stored data holds no old ID, and the process still holds the old key (row 11).
- **THEN** The start fails with `ErrOldKeyHeld`, the text names `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` and `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE`, says to remove the one that is set, and names the command `opendustpan serve` with the new key alone. The server writes no warning and starts no listener.

#### Scenario: Plain wrapper refusal keeps the word rewrap
- **WHEN** A plain wrapper meets a store with a wrapper ID other than its own and no rotation exists (row 2).
- **THEN** The text keeps the word "rewrap" and names `opendustpan key-rotation`.

#### Scenario: No key and no wrapped key
- **WHEN** The process has no key and the store holds no wrapped key.
- **THEN** The server starts as on main. A process with no key and a store with a wrapped key fails with `ErrKeyNotConfigured`.

#### Scenario: Count of all families with a plain wrapper
- **WHEN** The process has a plain wrapper, and one data key, installation data key, session key version (also a retired one) or idempotency key holds another wrapper ID.
- **THEN** The start fails with `ErrWrapperMismatch`, and the text names the family, the count and both wrapper IDs. An item key under another ID refuses the start under the change `missing-key-encryption-keys`, except the narrow owner-approved exception of 31 December 2026 with its exact startup setting and proof.

#### Scenario: Idempotency key with an unheld ID
- **WHEN** The idempotency key row holds an ID that the wrapper does not hold.
- **THEN** The start fails at the table and never reaches the reset path. A held ID that does not open (damage) takes the reset path as on main, in each state of a rotation.

### Requirement: Restore across a rotation

A restore SHALL need the key of every wrapper ID of the manifest and of every staged record, marked or not, by default, and SHALL be refused while a rotation is started. Only the narrow lost-key exception of the change `missing-key-encryption-keys` can accept an exact lost key ID.

#### Scenario: Manifest with two IDs and a plain wrapper
- **WHEN** The manifest holds two wrapper IDs and the wrapper holds one of them.
- **THEN** The restore fails with `ErrWrapperMismatch` for the ID that the wrapper does not hold, and the check does not accept one ID of the two.

#### Scenario: Manifest with two IDs and a rotating wrapper
- **WHEN** The manifest holds the old and the new ID and the wrapper holds both.
- **THEN** The key check passes.

#### Scenario: Manifest lists each family of the backup
- **WHEN** A backup holds an item key under a wrapper ID that no data key holds, on SQLite and on PostgreSQL.
- **THEN** The manifest lists that ID. The key check opens the item key with its blob in the backup, and refuses the backup when it does not open, except the narrow owner-approved missing-key exception of `missing-key-encryption-keys` with its preview, exact selection and proof.

#### Scenario: Restore while a rotation is started
- **WHEN** A rotation is started and a restore starts.
- **THEN** The restore fails in `admitStart` with the NEW 409 code `restore.key-rotation-active` and changes nothing.

#### Scenario: Lost key exception in a restore
- **WHEN** The restore meets a lost key and the operator claims the narrow owner-approved exception of 31 December 2026.
- **THEN** The exception applies only to a proven historical event log, an obsolete plan or a job log, and only with the exact preview of counts, a separate explicit selection in that restore, an independently readable copy for required retained evidence, an audit of the loss, unreadable marks, no replay and no deletion. It never applies to state, secrets, an active plan, installation or namespace data keys, unknown material or mixed uses, and a key kind or content label alone is insufficient.

### Requirement: Backup during a rotation

The server SHALL refuse a backup while a rotation is started, and SHALL refuse a rotation start while a backup runs. This rule is reviewer-prescribed.

#### Scenario: Backup after a start
- **WHEN** A rotation is started and a backup starts.
- **THEN** The backup fails with `ErrRotationActive` (409 `backup.key-rotation-active`) and writes no backup row.

#### Scenario: Scheduled backup refused
- **WHEN** A scheduled backup meets a started rotation.
- **THEN** The refusal is logged and one audit entry of outcome `failure` is written.

#### Scenario: Backup that ends after a start
- **WHEN** A rotation starts after a backup started and before it writes its manifest.
- **THEN** The generation of the singleton row is not the generation that the backup stored at its begin, the backup fails and writes no manifest. The check compares the generation, not a wall clock.

### Requirement: Authorize a rotation

The server SHALL authorize start, resume, finish and the reads of a rotation with the action `installation:rotate-key-encryption-key` on `ServerObject()`, at the route and again at the service. Only the site administrator SHALL hold the action, and start, finish and an exclusion SHALL need a fresh step, whatever the setting `freshAuthEnabled` says (lead, 2026-12-21, on the owner decision of 2026-11-20).

#### Scenario: Site administrator with a fresh step
- **WHEN** The site administrator starts or finishes with a console session that has a fresh step.
- **THEN** The call is allowed.

#### Scenario: Other roles at the route
- **WHEN** An account administrator, an operator or a namespace administrator calls any of the routes of a rotation, a check or an exclusion.
- **THEN** The answer is 403 and the denial entry is written.

#### Scenario: Caller without the action at the service
- **WHEN** A caller without the action calls `Start`, `Resume`, `Finish`, `Show` or `List` of the service, as if the route check were missing.
- **THEN** The call returns `ErrRotationDenied`, writes one audit entry of outcome `denied` with the action and the object, and changes nothing. A check that cannot run returns `ErrAccessUnchecked`. A test that removes the service check fails.

#### Scenario: Missing fresh check at the service
- **WHEN** `Start` or `Finish` gets a nil fresh check or one that returns an error.
- **THEN** The call fails with the fresh-step error and changes nothing.

#### Scenario: Access token at the route
- **WHEN** A caller sends an access token to start or finish.
- **THEN** The answer is `mfa.fresh-step-required`.

#### Scenario: Fresh guard of the start and finish routes
- **WHEN** A request reaches the start or the finish route.
- **THEN** `Handler.freshAlways` calls `requireAlwaysFresh` (`internal/api/server/freshness.go`) before the handler runs. The setting `freshAuthEnabled` does not turn the step off. A request with no console session gets 403 `mfa.fresh-step-required`. A request with an old sign-in gets the same 403 with the path of a new sign-in. Each refusal writes one failure entry for `installation:rotate-key-encryption-key` on `ServerObject()`, and the rotation does not change. The route that excludes records has the same guard. The resume route, the check route and the read routes have no fresh guard.

### Requirement: Stage the old key

The process SHALL read the old key from `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` or `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE`, never from a flag.

#### Scenario: Value and file together
- **WHEN** Both variables are set.
- **THEN** The start fails with a text that names both variables.

#### Scenario: Variables are sensitive
- **WHEN** The process has started.
- **THEN** Both variables are in `SensitiveEnvs`, `clearSensitiveEnv` clears them, and a read of the process environment by name finds neither.

#### Scenario: Zero the old key bytes
- **WHEN** The old wrapper is built.
- **THEN** The decoded bytes and the raw text are zeroed after use.

#### Scenario: Strict file open
- **WHEN** The old key file is not a regular file, has a mode bit for group or others, or is a link that leads outside its directory (a link to a path outside the directory, or an absolute link).
- **THEN** The start fails and names `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE`. The file opens through `os.OpenRoot` of its directory and the open of its name in that root, and the mode and the file type are read from the open descriptor.

#### Scenario: Kubernetes Secret volume
- **WHEN** The old key file is a relative link such as `key` to `..data/key` and `..data` is a link to a directory, all inside the one directory, and the file has mode 0400.
- **THEN** The file opens and the key loads.

#### Scenario: Bad value
- **WHEN** The value is not base64, or does not decode to 32 bytes, or its wrapper ID equals the ID of the new key.
- **THEN** The start fails and the text holds no key bytes.

### Requirement: Rotation API and command

The server SHALL give five routes under `/api/dustpan/v1/key-rotations`, two under `/api/dustpan/v1/key-record-checks` and two under `/api/dustpan/v1/key-exclusions`, and the command `opendustpan key-rotation` SHALL be a client of them. The command SHALL read no key variable.

#### Scenario: Routes
- **WHEN** A caller with the action calls `POST /key-rotations`, `GET /key-rotations`, `GET /key-rotations/{id}`, `POST /key-rotations/{id}/resume` and `POST /key-rotations/{id}/finish`.
- **THEN** Start answers 202 with an `Idempotency-Key`, the reads answer state, wrapper IDs, counts of each family, pending deletes and the operation state, and no route answers with key bytes. There is no abort route.

#### Scenario: Routes of the check and of the exclusions
- **WHEN** A caller with the action calls `POST /key-record-checks`, `GET /key-record-checks/{id}`, `GET /key-exclusions`, and with a fresh step `POST /key-exclusions`.
- **THEN** The answers hold states, counts, findings and exclusions, and no key bytes.

#### Scenario: Strict decode
- **WHEN** The start body holds a field, for example `key`.
- **THEN** The answer is 400 and the field is not stored or logged.

#### Scenario: Status and resume
- **WHEN** The user runs `opendustpan key-rotation check`, `status`, `resume` or `exclusions` with a token.
- **THEN** The command sends the matching requests and prints the result.

#### Scenario: Settings of the command
- **WHEN** The user runs a command of the group `opendustpan key-rotation`.
- **THEN** The command takes the settings `SettingsFor("server", "ca-file", "allow-tls12")` and no `target`. The store check (`internal/cli/store_check.go:11`) takes `SettingsFor("server", "ca-file", "allow-tls12", "target")`, but a rotation holds no backup target.

#### Scenario: Start and finish print the path
- **WHEN** The user runs `opendustpan key-rotation start`, `finish` or `exclude`.
- **THEN** The command sends no request and prints the documented path (password sign-in as a local user, read of the CSRF value, the call with the cookie, the CSRF header and `Origin`) and the page `docs/guides/key-rotation.md`.

#### Scenario: Documented API path
- **WHEN** A person follows the page with a local-user password sign-in, on an installation whose MFA policy asks site administrators for no second factor.
- **THEN** The session has a CSRF value, and start and finish with the cookie, the CSRF header and `Origin` pass the fresh step.

#### Scenario: Second-factor rule
- **WHEN** The installation has a second-factor rule, and a password sign-in answers 403 `local-user.second-factor-required` (`docs/guides/local-users.md:51-54`).
- **THEN** Start and finish need a console session from a passkey sign-in in a browser. The page documents no `curl` path for that case (owner, Q-3, option (a)).

### Requirement: Keep blobs in targets

The rewrap SHALL delete the old item key blob in the live store only, and SHALL hold no backup target.

#### Scenario: Targets keep old blobs
- **WHEN** The rewrap of an item key ends and a backup target holds the old blob.
- **THEN** The live store does not hold the old blob and the target does.

### Requirement: Document the retained old wraps

The user documentation SHALL say that old wraps stay in database history, in backups and, until the cleanup, in item key blobs that no record names.

#### Scenario: First section of the page
- **WHEN** A person reads `docs/guides/key-rotation.md`.
- **THEN** The first section says that a rotation does not protect against a person who holds the old key and a copy of the database or a backup from before the finish, and names the vacuum, the delete of old backups and the rotation of the session keys with `retireAll` as steps of the operator. It says that an item key blob of a write that failed can hold an old wrap until the cleanup deletes it, and gives the grace period.
