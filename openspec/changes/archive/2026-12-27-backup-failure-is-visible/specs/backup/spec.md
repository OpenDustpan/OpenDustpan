## ADDED Requirements

### Requirement: A failed backup names its cause

The server SHALL give each failed backup one cause from the fixed list `state-unreadable`, `blob-missing`, `blob-damaged`, `blob-store`, `data-removed`, `database`, `target`, `refused`, `stopped` and `other`. The error text of the row SHALL name the step that failed and, when it is known, the object. The text SHALL NOT hold driver text, a secret or state content.

#### Scenario: The state of a deleted workspace does not open
- **WHEN** a backup cannot open the state of a deleted workspace
- **THEN** the text names the namespace and the workspace, says that the workspace is deleted, and the cause is `state-unreadable`

#### Scenario: A purge while the backup runs
- **WHEN** a purge removes a workspace after the backup read the data and before it opened the state
- **THEN** the backup fails with the cause `data-removed`, the text names the workspace by its ID and says to start the backup again, and the next backup succeeds

#### Scenario: Damaged bytes of a state
- **WHEN** the bytes of a state are damaged at the start, in the middle or at the end
- **THEN** the text names the namespace and the workspace

#### Scenario: An unknown error
- **WHEN** a backup fails with an error that the server does not know
- **THEN** the cause is `other` and the text names the step and no part of the error

### Requirement: A failed backup writes one log line with its cause

The server SHALL write one log line for each failed backup, with the backup ID, the cause and the text. A name in it SHALL NOT start a new line.

#### Scenario: A name with a line break
- **WHEN** the object of a failed backup has a line break in its name
- **THEN** the log holds one line and the line break is escaped

### Requirement: A failed backup writes one audit entry

The server SHALL write one audit entry with the outcome `failure` and the cause in the transaction that ends the row of a failed backup.

#### Scenario: A backup ends with an error
- **WHEN** a backup fails
- **THEN** the audit log of the installation holds one entry with the backup ID and the cause

#### Scenario: The operation of a backup stopped
- **WHEN** the server marks failed a backup whose operation ended with no end write
- **THEN** the audit log holds one entry with the cause `stopped`

### Requirement: A failed backup does not stop the next one

The server SHALL start a backup after a failed one with no action of a person.

#### Scenario: The cause is gone
- **WHEN** a backup failed and its cause is gone
- **THEN** the next backup starts and succeeds
