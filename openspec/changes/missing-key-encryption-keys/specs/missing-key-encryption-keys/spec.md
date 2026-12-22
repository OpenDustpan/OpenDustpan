## ADDED Requirements

### Requirement: Count the item keys at the start

The server SHALL refuse to start when an item key that is not shredded names a key-encryption key that the server does not hold and that no stored record accepts.

#### Scenario: Item key of a missing key
- **WHEN** the database holds one item key of another key and no data key
- **THEN** the start fails, and the text names the key ID, the number of its item keys and `DUSTPAN_ACCEPT_MISSING_KEYS`

#### Scenario: Shredded item key
- **WHEN** only shredded item keys name the other key
- **THEN** the server starts

### Requirement: Accept a missing key at the start

When the setting names exact IDs of missing keys that wrap item keys only, the server SHALL store one record and one audit entry for each ID in one transaction, and SHALL start.

#### Scenario: Named key
- **WHEN** the setting names the missing key
- **THEN** the server starts, the record holds the ID, the source, the time and the count, and a later start without the setting works

#### Scenario: Data key
- **WHEN** a named ID wraps a data key or an installation data key
- **THEN** the start fails and no record is written

#### Scenario: Item key that protects state
- **WHEN** a named ID wraps an item key with the content `state`, with no content or with an unknown content
- **THEN** the start fails, the text says that this key cannot be accepted, and no record is written

#### Scenario: Key that is not missing
- **WHEN** a named ID is the ID of a held key, or no record names it
- **THEN** the start fails and no record is written

#### Scenario: Record of another key
- **WHEN** a record accepts one ID and an item key names a second missing ID
- **THEN** the start fails and names the second ID

### Requirement: Accept a missing key at a restore

When a restore request names each missing key and each of them wraps item keys only, the restore SHALL go on, SHALL keep the item keys as they are, and SHALL store the same records in the transaction of the swap.

#### Scenario: Refused restore
- **WHEN** a backup has a missing key that the request does not name
- **THEN** the restore ends failed with `restore.keys-missing` before maintenance mode, its answer lists the key with the counts of event logs, plans and job logs, the live data stays the same, and a denial entry exists

#### Scenario: Named key
- **WHEN** the request names the one missing key
- **THEN** the restore succeeds, the records of the held key open, and the server starts again without the setting

#### Scenario: Item key that protects state in a backup
- **WHEN** the request names a missing key that wraps an item key with the content `state`, with no content in a backup of the current schema, or with an unknown content
- **THEN** the restore refuses before maintenance mode, its answer shows the key as not acceptable, and the live data stays the same

#### Scenario: Backup from before the content column
- **WHEN** a backup of an older schema has item keys of the kinds `state`, `plan` and `job-log`
- **THEN** the restore reads them as event logs, plans and job logs, and an operator can accept their missing key

#### Scenario: Changed content in a backup with the key held
- **WHEN** a person who can write to the target changes the content of an item key from `state` to `events` and corrects each digest, and the server holds the key
- **THEN** the item key does not open, and no read gives its content

#### Scenario: Changed content in a backup with the key lost
- **WHEN** the same change is made, the server does not hold the key, the request names it, and the backup has a state row that is sealed with that item key
- **THEN** the restore refuses before maintenance mode, because the state row and the content disagree

#### Scenario: Next restore
- **WHEN** a later restore of a backup with the same missing key does not name it
- **THEN** the restore refuses, although a record accepts the key

#### Scenario: Damage is not a missing key
- **WHEN** the key of the server does not open its own record, or a read of the storage fails
- **THEN** the restore does not go on, whatever keys the request names

### Requirement: Keep state out of the exception

The server SHALL store the content of each item key, and SHALL refuse to seal state with an item key whose record does not have the content `state`.

#### Scenario: State under an exempt key
- **WHEN** code asks the sealer to seal state with the item key of an update whose record has the content `events`
- **THEN** the sealer returns an error and seals nothing

### Requirement: Show the accepted keys

The server SHALL list the stored records to a caller with the action `server:restore`.

#### Scenario: List
- **WHEN** a caller with the action reads the list
- **THEN** each record shows the ID, the source, the actor, the time and the count, and no key material

#### Scenario: Caller without the action
- **WHEN** a caller without the action reads the list
- **THEN** the answer is 403 and a denial entry exists
