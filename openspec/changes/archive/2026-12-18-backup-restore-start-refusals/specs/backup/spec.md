## ADDED Requirements

### Requirement: Second start names the running operation

When a backup start or a restore start finds an operation of its kind that runs, the server SHALL answer 409 with the code `backup.already-running` or `restore.already-running` and the ID of the running operation. The answer SHALL NOT name an operation of the other kind, because each kind has its own action.

#### Scenario: Second backup start
- **WHEN** a backup runs and a second backup start arrives
- **THEN** the answer is 409 with the code `backup.already-running` and the ID of the running backup

#### Scenario: Second restore start
- **WHEN** a restore runs and a second restore start arrives
- **THEN** the answer is 409 with the code `restore.already-running` and the ID of the running restore

### Requirement: Backup command does not advise a rerun

When the server answers `backup.already-running`, the backup command SHALL say that the server continues the named backup and give the read of its state, and SHALL NOT tell the operator to run the backup again.

#### Scenario: Hostile ID in the answer
- **WHEN** the answer names an ID that is not a backup ID
- **THEN** the command prints no such text

### Requirement: Refused restore start is audited

When the server refuses a restore start, in the handler or in the restore service, the server SHALL write one audit entry of the action `server:restore` with the outcome `denied` for a 4xx answer or `failure` for a 5xx answer, and SHALL NOT put pointer text or an object key in it. The entry SHALL name the backup only when the request holds a valid backup ID.

#### Scenario: Unknown backup
- **WHEN** a restore start names a backup that does not exist
- **THEN** one entry with the outcome `denied` names the backup ID

#### Scenario: Body that is not valid
- **WHEN** a restore start has a body that is not valid or a backup ID that is not valid
- **THEN** one entry with the outcome `denied` names no backup and holds no text of the body
