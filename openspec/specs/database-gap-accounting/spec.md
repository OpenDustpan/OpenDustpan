# database-gap-accounting Specification

## Purpose
A temporary loss of the database must not exhaust the retries of a durable
operation. The runner distinguishes a database outage from a failed step or
a crashed worker, and the retention sweep stops when it loses its lock.

## Requirements

### Requirement: gap-gives-attempt-back

When a step of a durable operation fails because the database cannot be reached, the runner SHALL give the attempt back and SHALL NOT count a failure.

#### Scenario: The database cannot be reached
- **WHEN** a step error is a failed connection, a server shutdown or a read-only server
- **THEN** the operation is pending again with no failure counted

#### Scenario: The database answers too late
- **WHEN** a step error is a statement timeout or a full connection pool
- **THEN** the runner counts a failure

### Requirement: gap-keeps-a-failed-end

When a backup or a restore fails, the server SHALL store the end of the row, its record on the operation and, for a restore, its audit entries in one transaction. A later claim SHALL NOT turn that failure into a success.

#### Scenario: The end write does not reach the database
- **WHEN** a restore fails after its swap, and the database cannot be reached at the end write
- **THEN** the next claim runs the failed step again, and the restore ends failed

#### Scenario: The end write of a restore is too slow
- **WHEN** the end write of a failed restore meets a statement timeout or a full server
- **THEN** the attempt counts as a failure and the next one writes again. Only the last attempt writes the end without its audit entries, with a line in the log

#### Scenario: The answer of the end write is lost
- **WHEN** the end write of a failed backup or restore commits, and the server gets no answer
- **THEN** the next claim runs no step, and the operation ends failed

### Requirement: gap-expiry-does-not-count

When an instance wrote a heartbeat after its claim expired, the store SHALL NOT count that expiry against the expiry limit.

#### Scenario: The instance lived through the gap
- **WHEN** the claim of an instance expires, the instance writes a heartbeat, and another instance claims the operation
- **THEN** the count of the expiries does not change

#### Scenario: The instance crashed
- **WHEN** the claim of an instance expires with no later heartbeat of that instance, and another instance claims the operation
- **THEN** the count of the expiries goes up by 1

#### Scenario: The heartbeat came after the takeover
- **WHEN** an operation reached the expiry limit, and one of the counted instances wrote a heartbeat after its expiry
- **THEN** the store takes that expiry back, and the operation runs

### Requirement: stuck-step-has-a-limit

The server SHALL count the claims that expire since the last recorded step while the process of the holder lives, and SHALL end the operation failed at 20. The limit covers a step that returns after its claim expired. It does not cover a step that never returns, or a step that hangs while its claim is renewed. The end SHALL name the step, the count and the cause, and SHALL write one audit entry.

#### Scenario: 19 expiries
- **WHEN** an operation is claimed after 19 such expiries
- **THEN** the step runs

#### Scenario: 20 expiries
- **WHEN** an operation is claimed after 20 such expiries
- **THEN** the step does not run, the operation ends failed, and the audit log has one entry that names the step and the count

#### Scenario: A completed step in between
- **WHEN** a step completes
- **THEN** the count is 0

#### Scenario: The process of a holder stopped
- **WHEN** a claim expires with no later heartbeat of its holder
- **THEN** this count does not change, and the count of the expiries goes up by 1

#### Scenario: A restore after its swap
- **WHEN** the step after the swap of a restore reaches 20
- **THEN** the restore ends with the code `restore.data-not-checked`, and it does not end succeeded

#### Scenario: A restore after the check of its data
- **WHEN** a step after `after-apply` reaches 20
- **THEN** the restore ends failed with the code `restore.data-live`, and the CLI does not say to run the restore again

#### Scenario: The audit log names the step
- **WHEN** a restore ends because of this limit
- **THEN** the entry of its end has the outcome `failure` and the step in its reason

#### Scenario: A backup shows the count
- **WHEN** a person reads or checks a backup
- **THEN** the answer has the count as `livingExpiryCount` next to `expiryCount`, also after the backup ended failed at 20

### Requirement: server-bound-is-no-gap

When the server ended the session of a long transaction at one of its bounds, the store SHALL NOT report a gap. A backup whose target takes no data for the idle bound SHALL end failed with a reason, after one attempt.

#### Scenario: The target stops answering
- **WHEN** the target of a backup on PostgreSQL takes no data of a table file for 15 minutes
- **THEN** the backup ends failed, the error names the target, and no later attempt runs

#### Scenario: The server stops
- **WHEN** the session ends with 57P01, 57P02 or 57P03, or the connection closes with no code
- **THEN** the store reports a gap

### Requirement: stopped-restore-names-live-data

When the operation of a restore ended with no end write after the swap, the row SHALL have the text and the code of the live data.

#### Scenario: The restore stopped before the check of its data
- **WHEN** `swap` is recorded and `after-apply` is not
- **THEN** the row has the code `restore.data-not-checked`, and the text does not say to start the restore again

### Requirement: one-owner-for-each-process

The server SHALL use one instance ID, new at each start, for the claims, the heartbeat and the sink leases of a process.

#### Scenario: The program gives no instance ID
- **WHEN** a program starts two servers with no instance ID
- **THEN** each server has one random owner for all its runners and its heartbeat, and the two owners differ

### Requirement: sweep-checks-its-lock

The retention sweep SHALL check the connection of its lock before each batch and SHALL stop when the connection is dead.

#### Scenario: The lock connection dies
- **WHEN** the database closes the lock connection between two batches
- **THEN** the sweep stops with an error before the next batch

#### Scenario: Two sweeps run at once
- **WHEN** two sweeps purge the same units at the same time
- **THEN** each unit is purged one time and no sweep reports a failure

### Requirement: outage-backoff

While the store is unavailable, the claim loop, the schedules, the heartbeat and the audit sink shipping SHALL wait longer after each failure, with a random part, up to a limit.

#### Scenario: An outage of 60 seconds
- **WHEN** the store is unavailable for 60 seconds
- **THEN** the number of store calls of each loop stays below a fixed bound
