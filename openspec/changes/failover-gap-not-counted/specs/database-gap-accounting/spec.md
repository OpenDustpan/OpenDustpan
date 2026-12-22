## ADDED Requirements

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
