# audit-chain Specification

## Purpose
The audit chain is the tool-neutral audit log, with a hash chain for each scope. This capability covers the order in which the PostgreSQL store locks the server scope when it appends an entry of that scope. It does not cover the content of the entries or the audit of a namespace scope.

## Requirements

### Requirement: One lock order for the server audit scope

The PostgreSQL store SHALL take the lock of the audit scope `@server` as the first statement of each transaction that appends an entry of that scope, before it writes any other row, and SHALL refuse an append of an entry of that scope outside such a transaction.

#### Scenario: A passkey use with a regression and the removal of the same passkey
- **WHEN** a passkey use that finds a counter regression and the removal of the same passkey run at the same time, 50 times
- **THEN** each call ends with its own result, and no call fails with SQLSTATE 40P01

#### Scenario: Parallel writers of server entries
- **WHEN** 16 writers change sign-in provider configs at the same time, and each write appends an entry of `@server`
- **THEN** each write succeeds, and the hash chain of `@server` checks with no break

#### Scenario: An append outside a locked transaction
- **WHEN** a store function appends an entry of `@server` in a transaction that did not take the lock first
- **THEN** the append is refused with `audit.ErrInvalidEntry`, and nothing is stored

#### Scenario: A passkey use with no regression
- **WHEN** a person signs in with a passkey and the counter goes up
- **THEN** the store updates the counter without the `@server` lock

### Requirement: No instance overwrites the chain record of another

The store SHALL store a new audit chain record only when the stored record still equals the record that the writer read, compared and written in one statement. Otherwise it SHALL change nothing and return `audit.ErrChainRecordChanged`. The port SHALL offer no write of the record without this comparison.

#### Scenario: A write from an old read
- **WHEN** one instance stores a change of the record and a second instance writes a change from the record before it
- **THEN** the second write returns `audit.ErrChainRecordChanged` and the record of the first instance stays

#### Scenario: Concurrent writes from one read
- **WHEN** eight writers write a change from the same record at the same time
- **THEN** one write is stored and each other write returns `audit.ErrChainRecordChanged`

#### Scenario: No row
- **WHEN** the database holds no chain record and a writer writes a change
- **THEN** the write returns `audit.ErrChainStateMissing` and stores no row

### Requirement: A lost decision runs again

When another instance changed the audit chain record after the read of a start, a restore step or a migration, the server SHALL read the record again and decide again from it. After 10 lost writes it SHALL stop with an error and SHALL NOT store its decision.

#### Scenario: A start during the end of a migration
- **WHEN** an instance with the chain setting off reads the state on, and another instance stores the state off of an approved migration before the instance writes
- **THEN** the record keeps the state off, and no change waits

#### Scenario: Two marks at the same time
- **WHEN** one instance notes that the chain entered maintenance mode while another instance notes that a change waits
- **THEN** the record holds both notes

#### Scenario: A cleared note and a wait at the same time
- **WHEN** an instance left maintenance mode and clears the note, and another instance notes before the write that a change waits
- **THEN** the record keeps the wait and the note of maintenance mode

#### Scenario: A migration that continues after a later change
- **WHEN** the worker of a migration stops before its last write, and a later approved change ends before the worker continues
- **THEN** the migration ends with `audit.ErrChainRecordChanged`, and the record holds the later change

#### Scenario: A worker that starts late keeps the wait of another instance
- **WHEN** a migration worker stops before its first read or before its last write, another worker ends the same change, and an instance then waits for another change
- **THEN** the first worker writes nothing, and the wait and its maintenance mode stay

#### Scenario: A migration whose change was withdrawn
- **WHEN** an instance withdraws the waiting change while the worker of its migration is stopped, also when an instance then waits again
- **THEN** the worker writes nothing more, and the record stays

#### Scenario: The swap of a restore and a write
- **WHEN** an instance writes the record while the swap of a restore runs
- **THEN** the write is in the record after the swap, or it returns `audit.ErrChainRecordChanged`

#### Scenario: A migration and a mark
- **WHEN** a mark of maintenance mode or of a replaced log is stored while a migration runs
- **THEN** the record after the migration holds the new state and the mark

#### Scenario: Each write loses
- **WHEN** each write of a starting instance loses
- **THEN** the start ends with an error, and the instance serves no request

### Requirement: An approval and a withdrawal of a chain change have one winner

The store SHALL start the migration of an approved change only when the change still waits in the record that the person decided from. It SHALL write the time of the approval to the record in the same transaction as the operation and the audit entry. An instance SHALL withdraw a waiting change only when no person approved it after the instance read the record.

#### Scenario: The withdrawal comes first
- **WHEN** an instance withdraws the change, and a person then approves it from an earlier read
- **THEN** the approval answers 409 with `audit.ErrNoChainChange`, and there is no operation and no entry of the approval

#### Scenario: The approval comes first
- **WHEN** a person approves the change after an instance read the record to withdraw it
- **THEN** the withdrawal stores nothing, the log names no withdrawal, and maintenance mode stays until the migration ends

#### Scenario: Another change ended first
- **WHEN** another change ends after the person decided, and an instance then waits again
- **THEN** the approval answers 409 with `audit.ErrChainRecordChanged`, and there is no operation and no entry of the approval

#### Scenario: An operation of an earlier version
- **WHEN** a migration runs and the record has no time of its approval
- **THEN** the migration fails after one run, the change still waits, and a new approval works

### Requirement: Each audit entry has a byte limit

The store SHALL refuse an entry with a text field over the byte limit of the field with `audit.ErrInvalidEntry`, before it writes a row. Each text field that a writer sets SHALL have a limit.

#### Scenario: Each field one byte over its limit
- **WHEN** a writer appends an entry with one text field one byte over its limit
- **THEN** the append returns `audit.ErrInvalidEntry`, and the last entry of the scope stays the last entry

#### Scenario: The next entry after a refusal
- **WHEN** a writer appends a valid entry after the refused one
- **THEN** the entry gets the next sequence, and the chain check passes
