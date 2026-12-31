## ADDED Requirements

### Requirement: Another worker ends a restore whose holder died

The server SHALL run a restore as a durable operation of the kind `restore`. When the worker that holds the claim dies, another worker SHALL claim the operation after the lease ends and SHALL continue it from the step after the last recorded step. The swap SHALL commit its data and the record of its step in one transaction, so a restore swaps at most once.

#### Scenario: Holder dies during the copy
- **WHEN** the holder dies while it copies a blob into the live blob store
- **THEN** another worker runs the copy again, the restore succeeds, and no staging area and no temporary blob key stays

#### Scenario: Holder dies while its swap waits
- **WHEN** the holder dies in the swap step, while its swap waits for the swap lock
- **THEN** the dead holder changed no live data, another worker swaps, and the restore succeeds with the data of the backup

#### Scenario: Holder dies after the swap commits
- **WHEN** the holder dies after its swap committed
- **THEN** the next worker reads the recorded swap step and continues with no second swap

### Requirement: The swap raises the failover version of each restored namespace

The swap of a restore SHALL set the failover version of each restored namespace to one more than the version in the backup, in the transaction that makes the data live. The server SHALL refuse a write whose fence does not have the current version with `namespace.ErrFenced`.

#### Scenario: Write with the version of the backup
- **WHEN** the swap committed and a write comes with the fence version that the backup holds
- **THEN** the server refuses the write and changes nothing

### Requirement: The swap refuses a revoked right

Before the swap changes data, the server SHALL check in the swap transaction that the right `server:restore` of the person who started the restore was not revoked. When the restore replaces the access tables because that person held `server:restore-access` at the start, the server SHALL check that right too. A person who is disabled or deleted SHALL count as revoked, except when the expiry of a temporary administrator disabled the person. A right that only expired SHALL NOT stop the swap. When the check fails with an error, the server SHALL NOT swap.

#### Scenario: Right revoked during the restore
- **WHEN** an administrator revokes the right of the person after the start and before the swap
- **THEN** the restore ends failed, the live data stays, the error names the person and the revocation and says that another administrator can start the restore again, and the audit log holds a denied entry

#### Scenario: Right expired during the restore
- **WHEN** the right of the person expires after the start and before the swap
- **THEN** the restore continues and swaps

#### Scenario: Same subject made again
- **WHEN** the person is deleted and a new principal gets the same subject before the swap
- **THEN** the rights of the new principal do not count and the restore ends failed

#### Scenario: Error of the check
- **WHEN** the server cannot read the rights
- **THEN** the restore stops before the swap and the live data stays

#### Scenario: Token of the start revoked
- **WHEN** the access token that started the restore is revoked and the right of the person stays
- **THEN** the restore continues, and the restore row and its audit entry name the ID of the token

### Requirement: A restore that failed after its swap ends failed

When a step fails after the swap, the server SHALL record the failure under the claim before it does any other work of the end. Another worker that takes the restore over SHALL end it failed with the recorded error, and SHALL never end it succeeded from the recorded steps. A failure record that is not valid SHALL count as a failure.

#### Scenario: Worker stops after it recorded the failure
- **WHEN** a check of the restored data fails and the worker stops at any point before the end of the restore
- **THEN** another worker ends the restore failed with the error of the check

#### Scenario: Worker stops on the success path
- **WHEN** a worker stops at any point after the swap and no step failed
- **THEN** another worker does the remaining steps and ends the restore succeeded with one swap

### Requirement: Unchecked data keeps maintenance mode

The swap SHALL mark the restored data as not checked, in its own transaction. The server SHALL clear the mark in the transaction that records that the checks passed. While a running restore has the mark, the server SHALL refuse each leave with the code `maintenance.restore-unchecked` and the ID of this restore, also a leave that names it. When a restore fails after its swap and the restored data did not pass its checks, the installation SHALL stay in maintenance mode. It SHALL stay so until a later restore ends with data that passed its checks, or an operator leaves the mode. A failure or a cancel before the swap SHALL leave the mode that the restore entered, unless the data of an earlier restore is unchecked. A maintenance mode that an operator entered SHALL stay.

While the mode is on, `GET /api/dustpan/v1/maintenance` SHALL name the restore with its ID, the code `restore.data-unchecked` and a fixed text. The answer SHALL hold no part of the stored error. The server SHALL give this part only to a principal with `server:maintenance`.

While an unchecked restore keeps the mode, a leave SHALL name this restore. A leave that names no restore or another one SHALL be refused with the code `maintenance.restore-unchecked` and the ID of the restore. A leave that names a restore while none keeps the mode SHALL be refused with the code `maintenance.no-unchecked-restore`. The server SHALL refuse an ID that has not the format of a restore ID before it uses the ID. It SHALL compare the ID in the transaction that ends the mode. A refused leave SHALL change nothing and SHALL write a denied audit entry. An accepted leave SHALL need the action `server:maintenance`, SHALL write an audit entry in the same transaction that names the person, the restore, its code and the acknowledged risk, and SHALL be an override and not validation. The restore SHALL keep the state `failed` and its visible warning. Messages, answers and documentation SHALL NOT describe the override as validation. In normal operation a leave SHALL answer 200 and change nothing. An automatic leave of the server SHALL NOT end the mode that an unchecked restore keeps. Health probes SHALL disclose no restore details.

#### Scenario: Check of the restored data fails
- **WHEN** a check of the restored data fails after the swap
- **THEN** the restore ends failed, the installation stays in maintenance mode, and the answer names the restore

#### Scenario: Leave during the checks
- **WHEN** an operator or a change of the audit chain leaves the mode after the swap of a restore and before the end of its checks
- **THEN** the server refuses the leave with the ID of the restore that runs, and the mode stays

#### Scenario: Operation ends while a server ends the rows
- **WHEN** the operation of a restore ends after a server read the ended operations and before it ends the rows
- **THEN** the row waits for the next round, which fences the namespaces, writes the audit entry and keeps the mode

#### Scenario: Checks passed before the failure
- **WHEN** the restored data passed its checks and a later step fails
- **THEN** the restore ends failed and the server leaves the maintenance mode that the restore entered

#### Scenario: Operator leaves with the controlled override
- **WHEN** an authorized operator leaves the mode and names the exact unchecked restore that keeps it
- **THEN** the installation is open, one audit entry names the person, the restore, its code and the acknowledged risk, and the restore stays `failed` with its warning

#### Scenario: Operator without the right tries the override
- **WHEN** a caller without `server:maintenance` sends the explicit leave
- **THEN** the answer is 403, the installation stays in maintenance mode and no leave audit entry is written

#### Scenario: Operator names no restore or another one
- **WHEN** an operator leaves the mode and does not name the unchecked restore that keeps it
- **THEN** the server answers 409 with the ID of this restore, stays in maintenance mode, and writes a denied audit entry

#### Scenario: Another restore ends between the read and the leave
- **WHEN** an operator reads the unchecked restore, another restore then ends with unchecked data, and the operator leaves with the first ID
- **THEN** the server answers 409 with the ID of the later restore

#### Scenario: Change of the audit chain ends
- **WHEN** a change of the audit chain ends while an unchecked restore keeps the mode
- **THEN** the installation stays in maintenance mode

#### Scenario: Later restore passes its checks
- **WHEN** a later restore ends with data that passed its checks
- **THEN** the server leaves the mode and names no unchecked restore

#### Scenario: Error text with a path and a host
- **WHEN** the stored error of the restore holds a file path and a host name
- **THEN** the maintenance answer holds neither of them

#### Scenario: Caller without the right
- **WHEN** a caller without `server:maintenance`, or with no credential, reads the maintenance state or a health probe
- **THEN** no answer names the restore

### Requirement: A stale holder of a restore changes nothing

The server SHALL check the claim of a restore before the stage step copies the backup, before each write of a live blob, before the cleanup deletes temporary blob keys, in the transaction of the swap, and before the first drop of an area. On PostgreSQL the check and the drops SHALL share one transaction. On SQLite an area is a file, so the server SHALL remove the files after the transaction of the check. A holder whose claim another worker took SHALL be refused with `durable.ErrClaimLost`.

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
