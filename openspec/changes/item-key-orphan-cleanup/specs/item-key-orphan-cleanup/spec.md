## ADDED Requirements

### Requirement: The server deletes the key blobs that no record names

The schedule `secret.item-key-cleanup` SHALL run each 6 hours. In each namespace it SHALL delete the item key blobs that no committed record names and that the blob store wrote at least 24 hours before the run. It SHALL NOT delete a blob that a record names, also when that record is shredded.

#### Scenario: A create that rolled back
- **WHEN** the transaction that creates an item key rolls back and 24 hours pass
- **THEN** the next run deletes the key blob of that write

#### Scenario: A young blob
- **WHEN** a key blob with no record is 23 hours old
- **THEN** the run keeps it

#### Scenario: A blob with a record
- **WHEN** a committed record names a key blob
- **THEN** no run deletes it

#### Scenario: The clock of the database
- **WHEN** a blob is older than 24 hours on the clock of the server and younger on the clock of the database
- **THEN** the blob stays

#### Scenario: Clocks that differ
- **WHEN** the clock of the blob store differs from the clock of the database by more than 15 minutes, or the clock of the server by more than 2 minutes
- **THEN** the run deletes no key blob in that namespace

### Requirement: The cleanup waits for a backup and a restore

The cleanup SHALL hold the lease of the blob deletes around each batch of deletes, and SHALL read again under the lease which blobs have no record. It SHALL delete no key blob while a backup runs or a restore checks or applies.

#### Scenario: A backup runs
- **WHEN** a backup runs and a key blob is an orphan
- **THEN** the run deletes nothing, and a run after the backup deletes the blob

#### Scenario: A restore names the blob
- **WHEN** a restore ends after the run listed the orphans, and a restored record names one of them
- **THEN** the run keeps that blob

### Requirement: Only the primary installation deletes

The cleanup SHALL delete nothing in a namespace whose primary installation is another one.

#### Scenario: A replica
- **WHEN** a run reads a namespace whose primary installation is another one
- **THEN** it deletes nothing there and goes on with the next namespace

### Requirement: A denied run names its cause

When the server refuses the cleanup in a namespace, the run SHALL delete nothing there and SHALL append an audit entry with the outcome `denied`. The entry SHALL say whether the grant is missing, the IP allowlist refused the run, or the server could not decide.

#### Scenario: An IP allowlist
- **WHEN** a namespace has an active IP allowlist
- **THEN** the key blobs stay, and the denied entry names the IP allowlist

### Requirement: Each run that deletes has an audit entry

The cleanup SHALL append an audit entry in the namespace before the first delete of each batch. The entry SHALL name the principal, the action, the count and the reason. When the server cannot store the entry, the run SHALL delete nothing in that namespace. A run that finds no orphan SHALL write no entry.

#### Scenario: Two orphans
- **WHEN** a run deletes two key blobs of a namespace
- **THEN** the audit log of the namespace has one entry with the count 2 and the subject `housekeeping:item-key-cleanup`

#### Scenario: The entry fails
- **WHEN** the server cannot store the audit entry
- **THEN** the key blobs stay

### Requirement: The API shows the grace period

`GET /api/dustpan/v1/settings` SHALL show the grace period of the cleanup as the read-only setting `itemKeys.orphanGrace`.

#### Scenario: Read the value
- **WHEN** an operator reads the settings of the installation
- **THEN** `itemKeys.orphanGrace` has the value `24h0m0s` and the source `default`

#### Scenario: A change is refused
- **WHEN** a caller sends a `PATCH` with `itemKeys.orphanGrace`
- **THEN** the server answers 409 and changes nothing
