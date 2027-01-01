# server-restore Specification

## Purpose
A restore replaces the access tables only when the caller holds the action server:restore-access. This capability covers the installation setting restore.replace-access-tables, which lets each holder of server:restore replace them. It covers what a restore does to the access tables and to the setting row, and the audit entries of the restore. It does not cover how a person signs in or how the server stores a setting.

## Requirements

### Requirement: Restore access setting default

While the installation setting is off, the server SHALL refuse to replace the access tables on a restore by a caller without server:restore-access.

#### Scenario: Default off refusal
- **WHEN** the setting is off and a caller with only server:restore restores a backup with access tables
- **THEN** the server keeps the access tables unchanged

### Requirement: Setting change writer rule

When a caller with server:manage-settings plus server:restore-access changes the setting with a fresh session step, the server SHALL save the new value.

#### Scenario: Allowed change saves
- **WHEN** an allowed caller changes the setting with a fresh session step
- **THEN** the server saves the new value

#### Scenario: Refused change
- **WHEN** a caller changes the setting without a fresh step or without both actions
- **THEN** the server refuses, keeps the value and writes no setting-change entry

### Requirement: Setting change audit

When a saved change of the setting commits, the server SHALL write an audit entry with the old and the new value.

#### Scenario: Change recorded
- **WHEN** a saved change commits
- **THEN** the audit entry holds the old and the new value

### Requirement: Restore with setting on

While the setting is on at apply start, the server SHALL let a caller with server:restore replace the access tables on restore.

#### Scenario: Widened restore
- **WHEN** the setting is on and a caller with server:restore restores
- **THEN** the server replaces the access tables

### Requirement: Widened restore keeps two paths

When a restore replaces the access tables, the server SHALL refuse a result with fewer than two working break-glass paths.

#### Scenario: Last path refused
- **WHEN** a widened restore leaves fewer than two paths
- **THEN** the restore fails with the code principal.no-working-break-glass and changes nothing

### Requirement: Invalid stored value fails closed

If the stored value is not true or false, then the server SHALL refuse to replace the access tables.

#### Scenario: Unknown value refused
- **WHEN** the stored value is not true or false at apply time
- **THEN** the server changes nothing

### Requirement: Effective value visible

When a permitted caller reads the installation settings, the server SHALL answer the stored value of the setting and its default.

#### Scenario: Read shows value
- **WHEN** a permitted caller reads the settings
- **THEN** the answer holds the value and the default

### Requirement: Widened restore audit

When a restore replaces the access tables because the setting is on, the server SHALL write a restore audit entry that names the widened path.

#### Scenario: Widened path recorded
- **WHEN** a widened restore commits
- **THEN** the restore entry names the widened path

### Requirement: Restore keeps the live setting row

While the caller of a restore does not hold server:restore-access, the server SHALL keep the live row of the restore access setting and SHALL NOT take the value from the backup.

#### Scenario: Backup with true, caller without the action
- **WHEN** a backup holds the value true and a caller with only server:restore restores it
- **THEN** the live value stays unchanged

#### Scenario: Backup value, caller with the action
- **WHEN** a caller with server:restore-access restores a backup that holds another value
- **THEN** the server takes the value of the backup and writes a setting-change audit entry with the old and the new value

### Requirement: Restore checks the audit chain before the swap

A restore SHALL walk the hash chain of each scope of the staged audit log before the swap, and SHALL refuse the backup as corrupt when a hash does not match the fields of its entry, a previous hash does not match the entry before it, or a sequence is missing. A scope without a chain SHALL be valid only when its first entry comes after a hashed change of the chain to off in the scope `@server` of the same log.

#### Scenario: Altered audit row
- **WHEN** a backup holds an audit entry whose subject differs from the subject that its hash covers
- **THEN** the restore fails with an error that names the scope and the sequence, and no live row changes

#### Scenario: Removed audit row
- **WHEN** a backup lacks an audit entry between two entries of the same scope
- **THEN** the restore fails as corrupt before the swap

#### Scenario: Scope after the chain went off
- **WHEN** the staged log holds a hashed change of the chain to off, and a scope whose entries hold no hash begins after it
- **THEN** the check accepts the scope

### Requirement: A temporary administrator names a principal that exists

The table `temp_admins` SHALL hold a foreign key from `principal_id` to `principals`, in the SQLite and the PostgreSQL schema. A restore that replaces the access tables SHALL refuse a backup with a `temp_admins` row whose principal the backup does not hold, and SHALL change nothing.

#### Scenario: Insert of a row with no principal
- **WHEN** a write inserts a `temp_admins` row for a principal ID that no principal has
- **THEN** the database refuses the row with a foreign key failure

#### Scenario: Backup with a dangling row
- **WHEN** a restore with `server:restore-access` gets a backup whose `temp_admins` row names a principal that the backup does not hold
- **THEN** the restore refuses the backup and the live data stays

### Requirement: The swap copies the durable operations in two passes

The server SHALL copy the durable operations and their steps of the live data into the restored data in two passes. The first pass SHALL run before the swap locks the durable control tables, so that a renewal of the claim of the restore does not wait for it. The second pass SHALL run under the lock and SHALL change only the rows that differ, so that the restored data ends with the rows of the live data at the lock. The server SHALL NOT change the lease of 30 seconds.

#### Scenario: A slow first pass keeps the claim
- **WHEN** the swap is held in the first pass, or after it, for longer than the lease while the worker renews the claim
- **THEN** each renewal succeeds, the swap runs once, and the restore operation succeeds with no expiry

#### Scenario: An operation and its step land during the first pass
- **WHEN** an operation and its step commit after the first pass copied the operations and before it copies the steps
- **THEN** the first pass skips that step and does not fail, and the second pass copies it

#### Scenario: Live rows change after the first pass
- **WHEN** a claim renews, an operation ends, and a new operation and a new step land after the first pass
- **THEN** after the swap the durable operations and steps equal the live rows at the lock, in all columns

### Requirement: A swap rolls back at most 3 times

The server SHALL count each try of the swap step of a restore on the restore row, under the fence of the step, before the swap. When 3 earlier tries rolled back, the server SHALL end the restore failed with the error `restore swap rolled back 3 times; the live data did not change; see the restore guide`, before it swaps again. The server SHALL append an audit entry at the first rollback and at the limit.

#### Scenario: Three rollbacks end the restore
- **WHEN** the swap of a restore rolls back in each try
- **THEN** the swap runs 3 times, the restore ends failed with the error of the limit, and the audit log holds the entry of the first rollback and the entry of the limit

#### Scenario: Fewer rollbacks let the restore succeed
- **WHEN** the swap rolls back 2 times and commits at the third try
- **THEN** the restore succeeds and the audit log holds only the entry of the first rollback

#### Scenario: A stale holder counts no try
- **WHEN** a holder whose claim another worker took counts a swap try
- **THEN** the store refuses it with `durable.ErrClaimLost` and the count does not change

### Requirement: A waiting restore swap does not stop new reads

While a restore swap waits for the swap lock behind a long snapshot read, for example a backup, a new snapshot read SHALL wait for the swap lock for at most one lock attempt of the swap, and SHALL NOT wait until the long read ends. The test of this rule SHALL measure the lock wait of each new read on the server with a lock timeout on the session of the read, and SHALL NOT measure time on the client.

#### Scenario: New reads during a waiting swap
- **WHEN** a long snapshot read holds the swap lock, the swap waits for the lock, and five new snapshot reads start
- **THEN** each new read ends before its lock timeout, and the swap ends only after the long read ends

#### Scenario: A swap that queues new reads
- **WHEN** an attempt of the swap waits for the lock with no lock timeout
- **THEN** the lock timeout of the first new read fires and the test fails

### Requirement: A restore that waits for the swap lock logs one warning

While a restore swap on PostgreSQL waits for the swap lock, the server SHALL log one warning after 500 ms. The wait counts all lock attempts of one swap. The warning SHALL hold no restore data.

#### Scenario: Swap waits past 500 ms
- **WHEN** a swap waits more than 500 ms behind the snapshot read of a backup
- **THEN** the server logs one warning, and the swap commits after the read ends

#### Scenario: Short wait
- **WHEN** a swap gets the lock before 500 ms
- **THEN** the server logs no warning

#### Scenario: Many attempts
- **WHEN** the same swap tries the lock again after the warning
- **THEN** the server logs no second warning

### Requirement: A restore locks a workspace whose apply gave no result

When a restore ends a job whose change of an OpenTofu workspace began, it SHALL lock the workspace in the same transaction. The change can have begun in the backup, or in the live data that the restore replaces. When the live record of the job does not decode, the restore SHALL lock the workspace too. A write-back SHALL get no lock. The lock SHALL name its cause, the restore and the job. Only a force-unlock SHALL end the lock. A later restore SHALL keep it. It SHALL NOT stop an operator who enters maintenance mode without force.

#### Scenario: Apply after the restore

- **GIVEN** a backup that was made after the change of an apply began
- **WHEN** an operator restores it and a second person runs `tofu apply`
- **THEN** the command fails because the workspace is locked, and it passes after a force-unlock

#### Scenario: Change that began only on the live server

- **GIVEN** a backup with a queued apply whose step `apply` began after the backup
- **WHEN** an operator restores the backup
- **THEN** the workspace is locked, the reason of the lock says that the job had begun a change on the live server, and the counts and the audit log have the lock

#### Scenario: Live record that nobody can read

- **GIVEN** a queued apply in the backup, and a live record of that job that does not decode
- **WHEN** an operator restores the backup
- **THEN** the workspace is locked, and the reason of the lock says that the live state could not be read

#### Scenario: Unlock without the right

- **WHEN** a caller without `unit:write-forced` unlocks the workspace
- **THEN** the server refuses the unlock and the lock stays

#### Scenario: Force-unlock by a job

- **WHEN** a job token asks for a force-unlock of a workspace with the lock of a restore, and the check of the route does not stop it
- **THEN** the workspace service refuses the request, the lock stays, and the audit log has one entry with the outcome denied

### Requirement: The restore answer counts the jobs and the locks

The answer of a restore SHALL give the count of the jobs that it ended `canceled`, of the jobs that it ended `failed`, and of the workspaces that stay locked by a restore. It SHALL leave the counts out when all are 0. A restore that fails after its swap SHALL give them too.

#### Scenario: Restore during an apply

- **WHEN** a restore ends 1 queued apply and 1 apply whose change began
- **THEN** the answer holds `jobs` with 1 canceled, 1 failed and 1 locked workspace

### Requirement: A restore that stops at its backup of the live data says why

When the backup of the live data fails, the restore SHALL end as failed with a text that names this step, gives the text of that backup, and says that the live data did not change. The server SHALL say that the live data did not change only for a stop before the first change of the live data.

#### Scenario: The backup of the live data fails
- **WHEN** a restore stops because its backup of the live data fails
- **THEN** the API and the CLI show the step, the cause and that the live data did not change, and the live data is equal to the data before the restore

#### Scenario: A stop after the swap
- **WHEN** a restore fails after the swap
- **THEN** no text says that the live data did not change
