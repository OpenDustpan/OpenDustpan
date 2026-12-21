## ADDED Requirements

### Requirement: Another worker ends a restore whose holder died

The server SHALL run a restore as a durable operation of the kind `restore`. When the worker that holds the claim dies, another worker SHALL claim the operation after the lease ends and SHALL continue it from the step after the last recorded step. The swap SHALL commit its data and the record of its step in one transaction, so a restore swaps at most once.

#### Scenario: Holder dies during the copy
- **WHEN** the holder dies while it copies a blob into the live blob store
- **THEN** another worker runs the copy again, the restore succeeds, and no staging area and no temporary blob key stays

#### Scenario: Holder dies inside the swap
- **WHEN** the holder dies inside its open swap transaction
- **THEN** the transaction rolls back, another worker swaps, and the restore succeeds with the data of the backup

#### Scenario: Holder dies after the swap commits
- **WHEN** the holder dies after its swap committed
- **THEN** the next worker reads the recorded swap step and continues with no second swap

### Requirement: A stale holder of a restore changes nothing

The server SHALL check the claim of a restore before the stage step copies the backup, before each write of a live blob, before the cleanup deletes temporary blob keys, and in the transaction of the swap and of each drop of an area. A holder whose claim another worker took SHALL be refused with `durable.ErrClaimLost`.

#### Scenario: Stale holder stages
- **WHEN** a holder whose claim another worker took runs the stage step
- **THEN** it copies nothing and leaves no staging area

#### Scenario: Stale holder copies a live blob
- **WHEN** a holder whose claim another worker took reaches the write of a live blob
- **THEN** it writes no live blob

#### Scenario: Stale holder swaps
- **WHEN** a holder whose claim another worker took runs the swap
- **THEN** the swap changes no live data and records no step

#### Scenario: Stale holder cleans up
- **WHEN** a holder whose claim another worker took runs the cleanup
- **THEN** it drops no area and deletes no temporary blob key

### Requirement: The server makes the name of a staging area

The server SHALL make the name of a staging area from the restore ID and the claim token. The store SHALL refuse a restore ID or a claim token that is not valid before it loads data. A start SHALL succeed when an area of an earlier restore remains.

#### Scenario: Hostile restore ID
- **WHEN** the staging port gets a restore ID with a path separator, dot segments or SQL text
- **THEN** the store refuses it and makes no area

### Requirement: The cleanup waits for a held lock at most 10 times

When a session holds a lock on the old data, the cleanup of a restore SHALL wait at most 5 s for the lock in one try, SHALL count the wait on the restore row, and SHALL try again. At the tenth wait the server SHALL end the restore failed with the reason on the row. The restored data SHALL stay live.

#### Scenario: Lock ends before the limit
- **WHEN** the lock on the old data ends before the tenth wait
- **THEN** the cleanup drops the old data and the restore succeeds with one swap

#### Scenario: Lock stays
- **WHEN** the lock on the old data stays through the tenth wait
- **THEN** the restore ends failed, the row names the reason, and the audit log holds the entry of the limit

### Requirement: Start and cancel of a restore check the right at each request

The server SHALL check `server:restore` at each start and each cancel of a restore. A caller without the right SHALL get 403 with the code `access.denied`. The refusal SHALL change no restore, and the server SHALL write the denial to the audit log.

#### Scenario: Start after the right is revoked
- **WHEN** a caller loses the right and starts a restore
- **THEN** the answer is 403 `access.denied`, no restore row exists for the request, and the audit log holds the denial

#### Scenario: Cancel after the right is revoked
- **WHEN** a caller loses the right and cancels a running restore
- **THEN** the answer is 403 `access.denied`, the restore continues, and the audit log holds the denial

### Requirement: A cancel before the swap stops the restore

When a caller cancels a restore before its swap, the server SHALL commit no swap and SHALL end the restore row failed. After the swap, the server SHALL refuse the cancel with 409 and the code `restore.swapped`.

#### Scenario: Cancel before the swap
- **WHEN** a cancel lands before the swap commits
- **THEN** the live data stays and the restore row ends failed

#### Scenario: Cancel after the swap
- **WHEN** a cancel comes after the swap committed
- **THEN** the answer is 409 `restore.swapped` and the restore runs to its end

### Requirement: A restore start needs a worker

When no worker claimed work for 2 lease periods, the server SHALL refuse the start of a restore with 503 and the code `worker.absent`, SHALL name the command that starts a worker, and SHALL store no restore.

#### Scenario: No worker
- **WHEN** a caller starts a restore and no worker claimed work for 2 lease periods
- **THEN** the answer is 503 `worker.absent` and no restore row exists for the request
