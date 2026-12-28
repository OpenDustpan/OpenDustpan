# restore-drop-schema Specification

## Purpose
After the swap of a restore on PostgreSQL, the old live data goes away in a step of its own. A lock on the old data delays that step and never undoes the restore.

## Requirements

### Requirement: Old data drops after the swap

When a restore on PostgreSQL has committed its swap, the server SHALL drop the schema of the old live data in the cleanup step, in a transaction of its own, with a lock_timeout of 5000 ms for each drop.

#### Scenario: Drop follows the swap
- **WHEN** RestoreSteps lists the steps of a restore
- **THEN** the cleanup step comes after the swap step and before the finish step

#### Scenario: Held lock waits
- **WHEN** a lock on the old live schema blocks the drop for longer than 5000 ms
- **THEN** the restore stays in `applying` with no failed try, the swap does not run again, the count of waits goes up by one, and the worker tries the cleanup again after a wait

#### Scenario: Lock goes away
- **WHEN** the session that holds the lock ends before the tenth wait
- **THEN** the next cleanup drops the old schema and the restore ends `succeeded`

#### Scenario: Second run changes nothing
- **WHEN** the cleanup runs again after the old schema is gone
- **THEN** it drops nothing and the missing schema is no error

### Requirement: Cleanup waits have a limit

While a lock blocks the cleanup of a restore, the server SHALL count at most 10 waits, and SHALL show the count, the limit and the reason of the last wait in the `cleanup` object of the restore.

#### Scenario: Wait is visible
- **WHEN** a cleanup has waited one time and an operator reads the restore
- **THEN** `cleanup` holds `deferrals` 1, `limit` 10 and the reason in `lastWait`, and the audit log holds one entry for the first wait

#### Scenario: Tenth wait ends the restore
- **WHEN** a cleanup waits for the tenth time
- **THEN** the restore ends `failed` with an error that says that the restored data is live, the swap stays, the server tries the drop one more time, and the audit log gets one more entry. The error names the command that drops the old schema. An old schema that still stays goes with the cleanup of a later restore

#### Scenario: Old schema harms nothing
- **WHEN** the old schema of a restore that ended still exists
- **THEN** a later restore succeeds and drops it, and a migration applies

### Requirement: The drop refuses a schema that is not its own

The server SHALL drop only a schema whose name the cleanup derives from a restore ID, and SHALL check the fence of the step before the first drop.

#### Scenario: Wrong schema refused
- **WHEN** the name of a schema to drop does not have the form of a staging schema or of the old schema of a restore
- **THEN** the store refuses it, and the transaction drops no schema

#### Scenario: Stale fence refused
- **WHEN** the cleanup presents a stale fencing token
- **THEN** the store refuses it and drops no schema
