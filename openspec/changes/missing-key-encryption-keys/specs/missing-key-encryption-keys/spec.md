## ADDED Requirements

### Requirement: Refuse a missing key at the start

The server SHALL refuse to start by default when a record that is not
shredded names a key-encryption key that the server does not hold. The
refusal SHALL name each missing key ID with its count and the setting that
selects an exact lost key ID.

#### Scenario: Item key of a missing key
- **WHEN** the database holds one item key of another key and no data key
- **THEN** the start fails, and the text names the key ID, the number of its item keys and `DUSTPAN_ACCEPT_MISSING_KEYS`

#### Scenario: Data key of a missing key
- **WHEN** the database holds a data key or an installation data key of another key
- **THEN** the start fails as on main and no setting accepts that key

#### Scenario: Shredded item key
- **WHEN** only shredded item keys name the other key
- **THEN** the server starts

#### Scenario: A stored acceptance is not a startup selection
- **WHEN** a record accepts a lost key from an earlier start or a restore, and the current start does not name the exact ID in `DUSTPAN_ACCEPT_MISSING_KEYS`
- **THEN** the start fails and no record is written

### Requirement: Accept an exact lost key at the start

When the startup configuration names exact IDs of missing keys and the
server proves that every item under each ID is a historical event log, an
obsolete plan or a job log, the server SHALL store one record and one audit
entry for each ID, mark each item unreadable, and start. The default remains
refusal.

#### Scenario: Named key with a proven historical event log
- **WHEN** `DUSTPAN_ACCEPT_MISSING_KEYS` names the missing key, each item under it is a proven event log of an ended update, and the start runs
- **THEN** the server starts, the record holds the ID, the source, the time, the counts and the actor, one audit entry of kind change holds the loss, the item has the unreadable mark, and a later start without the exact setting refuses

#### Scenario: Named key with an obsolete plan
- **WHEN** the named key wraps only a plan that the server proves is obsolete (not current, not awaiting approval, not queued or claimed for apply and not usable for apply or replay)
- **THEN** the start succeeds, the plan item is unreadable, and the audit entry holds its count

#### Scenario: Named key with a job log
- **WHEN** the named key wraps only a job log version
- **THEN** the start succeeds, the job log item is unreadable, and the audit entry holds its count

#### Scenario: Data key
- **WHEN** a named ID wraps a data key or an installation data key
- **THEN** the start fails, the text names the family and the ID, and no record is written

#### Scenario: Key that protects state or secrets
- **WHEN** a named ID wraps an item key with the content `state`, `state` or an unknown content, a checkpoint or state item, a session key version or the idempotency server key
- **THEN** the start fails, the text names the ID and each blocking use, and no record is written

#### Scenario: Active plan
- **WHEN** a named ID wraps a plan that is active: current, awaiting approval, queued or claimed for apply, or usable for a replay
- **THEN** the start fails, the text says that an active plan cannot be accepted, and no record is written

#### Scenario: Key kind or content alone is insufficient
- **WHEN** the content label says `events`, `plan` or `job-log`, but the proof from the item records does not show that exact permitted use
- **THEN** the start fails and no record is written

#### Scenario: Mixed uses
- **WHEN** one named ID wraps a permitted item and one item or record with a refused use
- **THEN** the start fails, names both uses, and writes no record for that ID

#### Scenario: Unknown material
- **WHEN** a named ID wraps a record whose use the server cannot prove
- **THEN** the start fails and writes no record

#### Scenario: Required retained evidence without a copy
- **WHEN** a live change record, incident record, retention rule or hold names an item under the named ID as required retained evidence, and no independently readable copy is verified without the lost key
- **THEN** the start fails, the text names each item and that an independently readable copy is missing, and no record or mark is written

#### Scenario: Required retained evidence with an independently readable copy
- **WHEN** each required retained-evidence item under the named ID has a copy that the server verifies without the lost key and whose digest matches the item
- **THEN** the start succeeds and the audit entry says the copy exists

#### Scenario: Key that is not missing or not used
- **WHEN** a named ID is the ID of a held key, or no record names it, or an item key under it is already shredded
- **THEN** the start fails and no record is written

#### Scenario: Setting form
- **WHEN** the setting holds a wildcard, a prefix, a repeated ID, an empty entry, more than 20 IDs or a character that is not printable ASCII
- **THEN** the start fails and writes no record

#### Scenario: Record of another key
- **WHEN** a record accepts one ID and an item key names a second missing ID
- **THEN** the start fails and names the second ID

### Requirement: Preview a restore and select a lost key separately

The server SHALL show the counts for each missing key in a restore preview
before it accepts a selection. It SHALL require a separate explicit
selection naming each exact lost key ID in each restore. Refusal stays the
default. Only proven historical event logs, obsolete plans and job logs
qualify, under the limits of the startup exception.

#### Scenario: Preview counts
- **WHEN** a check-only restore reads a backup with a missing key
- **THEN** the answer names the preview restore ID, each missing key ID, the proven counts of event logs, obsolete plans and job logs, each blocking use and each required retained-evidence item without a copy, and nothing changes

#### Scenario: Restore without a selection
- **WHEN** a restore meets a missing key and the request names no selection
- **THEN** the restore ends failed with `restore.keys-missing` before maintenance mode, its answer gives the preview counts, the live data stays the same, and a denial entry exists

#### Scenario: Selection after a preview
- **WHEN** a restore request names a completed preview restore ID for the same backup and target, and names each missing key ID exactly in `acceptMissingKeys`
- **THEN** the restore succeeds, the swap writes one accepted record and one audit entry for each selected ID, marks each item unreadable, and the answer lists the unreadable items

#### Scenario: Selection with no preview
- **WHEN** a restore request names a lost key ID but no completed check-only preview for that backup and target
- **THEN** the restore fails with `restore.preview-required` and changes nothing

#### Scenario: Stale preview
- **WHEN** the stored records or the backup counts change between the preview and the restore, or the request names a preview of another backup
- **THEN** the restore fails with `restore.preview-stale` and changes nothing

#### Scenario: Inherited selection
- **WHEN** a restore names no lost key ID, and the startup setting, a stored record or an earlier restore named that ID
- **THEN** the restore fails with `restore.keys-missing` and does not apply a selection

#### Scenario: Selection that is not missing or not allowed
- **WHEN** the request selects a key that is not missing, is not exact, or has a blocking use or a required retained-evidence item without a copy
- **THEN** the restore fails with `restore.key-not-missing`, `restore.invalid-missing-key` or `restore.key-not-allowed`, names the ID and each blocker, and changes nothing

#### Scenario: Active plan or state in a backup
- **WHEN** the selected lost key wraps a state item, a checkpoint, a secret, a data key, an installation key, an unknown item or a mixed use
- **THEN** the restore refuses before maintenance mode, its answer shows the blocker, and the live data stays the same

#### Scenario: Required retained evidence in a restore
- **WHEN** a required retained-evidence item under the lost key has no independently readable copy
- **THEN** the restore refuses before maintenance mode with `restore.retained-evidence-blocked`, names each item, and changes nothing

#### Scenario: Item key that protects state in a backup
- **WHEN** the request names a missing key that wraps an item key with the content `state`, with an empty content or with an unknown content
- **THEN** the restore refuses before maintenance mode, its answer shows the key as not acceptable, and the live data stays the same

#### Scenario: Backup row with no content field
- **WHEN** a row of an item key in a backup has no content field, because the backup is from before the column or because a person removed the field
- **THEN** the restore refuses the backup as damaged before maintenance mode, and the live data stays the same

#### Scenario: Changed content in a backup with the key held
- **WHEN** a person who can write to the target changes the content of an item key from `state` to `events` and corrects each digest, and the server holds the key
- **THEN** the item key does not open, and no read gives its content

#### Scenario: Changed use in a backup
- **WHEN** a person changes a plan from active to obsolete or changes the references of an item so that the proof would accept it
- **THEN** the restore reads the item records and refuses when the claimed use disagrees with them

#### Scenario: Next restore
- **WHEN** a later restore of a backup with the same missing key does not preview and select it again
- **THEN** the restore refuses, although a record accepts the key

#### Scenario: Damage is not a missing key
- **WHEN** the key of the server does not open its own record, or a read of the storage fails
- **THEN** the restore does not go on, whatever keys the request names

### Requirement: Mark unreadable items and prohibit replay

The server SHALL mark each item under an accepted lost key unreadable and
SHALL refuse every read and every replay or apply that needs its content.
The mark SHALL change no key, blob or row and SHALL be clearable only after
the server holds the key and proves that the item opens.

#### Scenario: Read of an unreadable item
- **WHEN** a person or a tool reads an event log, an obsolete plan or a job log under an accepted lost key
- **THEN** the answer is an error with the code `secret.key-lost-unreadable` that names the key ID, and never an empty value, an empty list or "not found"

#### Scenario: List keeps the metadata
- **WHEN** a person lists the history of a unit that holds an unreadable item
- **THEN** the item appears with its metadata and an unreadable marker, and the accepted record holds its count

#### Scenario: Replay is prohibited
- **WHEN** an operation would replay a journaled update, apply or retry a plan, rebuild a checkpoint or replay a job log under an accepted lost key
- **THEN** the operation is refused before it changes anything with an error that names the key ID

#### Scenario: Loss is not deletion
- **WHEN** a lost key is accepted at the start or at a restore
- **THEN** no redaction, shred, purge, tombstone or deletion ledger is written; every key row, item row and blob stays; and a backup keeps the rows and the blobs

#### Scenario: A deletion request is not an acceptance
- **WHEN** an operator asks to delete or redact an unreadable item, or runs a retention sweep
- **THEN** the ordinary authorization and redaction rules decide the request, and the lost key never authorizes the deletion

#### Scenario: Key found again
- **WHEN** a server starts that holds the accepted lost key and proves that an unreadable item opens
- **THEN** the item loses the unreadable mark in an audited transaction and reads work again, while the accepted record stays as history

#### Scenario: Forged clear of the mark
- **WHEN** a caller tries to clear the unreadable mark without the held key or without proving that the item opens
- **THEN** the clear fails and the item stays unreadable

### Requirement: Keep state, secrets and active uses out of the exception

The server SHALL store the content of each item key, and SHALL refuse to
seal state with an item key whose record does not have the content `state`.
The content is a first filter only: the server SHALL prove each actual use
from the item records and SHALL refuse unknown material and mixed uses.

#### Scenario: State under an exempt key
- **WHEN** code asks the sealer to seal state with the item key of an update whose record has the content `events`
- **THEN** the sealer returns an error and seals nothing

#### Scenario: State before its compare exists
- **WHEN** code asks for a new item key with the content `state`, or asks the sealer to seal state, and the restore has no compare of the content with the state rows
- **THEN** the sealer returns an error, makes no key and seals nothing

#### Scenario: Secrets are never waived
- **WHEN** a missing key wraps an installation data key that seals a sign-in secret, a session key version, the idempotency server key or a data key
- **THEN** the start and the restore refuse, and no setting or selection accepts the key

#### Scenario: An active plan is never waived
- **WHEN** a missing key wraps a plan that is current, awaiting approval, queued or claimed for apply, or usable for apply or replay
- **THEN** the start and the restore refuse and the answer names the active plan

#### Scenario: Mixed uses are never waived
- **WHEN** one missing key wraps a historical event log and also a state item, a secret, an active plan or an unknown item
- **THEN** the start and the restore refuse the whole key and name both uses

### Requirement: Required retained evidence needs an independently readable copy

When a live requirement names an item under a lost key as required retained
evidence, the server SHALL refuse the exception unless an independently
readable copy that opens without the lost key is verified and its digest
matches the item.

#### Scenario: No independently readable copy
- **WHEN** a required retained-evidence item under the lost key has only the copy under the lost key
- **THEN** the start and the restore refuse, name each item, and say that an independently readable copy is missing

#### Scenario: Verified independent copy
- **WHEN** the server verifies a copy without the lost key and its digest matches the item
- **THEN** the exception may proceed and the audit entry names the copy and the item

#### Scenario: Copy digest disagrees
- **WHEN** the copy opens but its digest does not match the item, or the copy itself needs the lost key
- **THEN** the exception stays blocked

### Requirement: Show the accepted keys

The server SHALL list the stored records and their unreadable counts to a
caller with the action `server:restore`.

#### Scenario: List
- **WHEN** a caller with the action reads the list
- **THEN** each record shows the ID, the source, the restore or preview ID, the actor, the time, the counts by proven use and the unreadable count, and no key material

#### Scenario: Caller without the action
- **WHEN** a caller without the action reads the list or runs a preview
- **THEN** the answer is 403 and a denial entry exists
