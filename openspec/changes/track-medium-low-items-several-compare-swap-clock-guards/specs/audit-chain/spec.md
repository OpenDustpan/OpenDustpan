## ADDED Requirements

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

#### Scenario: The swap of a restore and a write
- **WHEN** an instance writes the record while the swap of a restore runs
- **THEN** the write is in the record after the swap, or it returns `audit.ErrChainRecordChanged`

#### Scenario: A migration and a mark
- **WHEN** a mark of maintenance mode or of a replaced log is stored while a migration runs
- **THEN** the record after the migration holds the new state and the mark

#### Scenario: Each write loses
- **WHEN** each write of a starting instance loses
- **THEN** the start ends with an error, and the instance serves no request

### Requirement: Each audit entry has a byte limit

The store SHALL refuse an entry with a text field over the byte limit of the field with `audit.ErrInvalidEntry`, before it writes a row. Each text field that a writer sets SHALL have a limit.

#### Scenario: Each field one byte over its limit
- **WHEN** a writer appends an entry with one text field one byte over its limit
- **THEN** the append returns `audit.ErrInvalidEntry`, and the last entry of the scope stays the last entry

#### Scenario: The next entry after a refusal
- **WHEN** a writer appends a valid entry after the refused one
- **THEN** the entry gets the next sequence, and the chain check passes
