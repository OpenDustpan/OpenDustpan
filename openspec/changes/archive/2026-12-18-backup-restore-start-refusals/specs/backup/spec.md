## ADDED Requirements

### Requirement: Second start names the running operation

When a backup start or a restore start finds an operation of its kind that runs, the server SHALL answer 409 with the code `backup.already-running` or `restore.already-running` and the ID of the running operation.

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

When the restore service refuses a restore start, the server SHALL write one audit entry of the action `server:restore` with the outcome `denied` for a 4xx answer or `failure` for a 5xx answer, and SHALL NOT put pointer text or an object key in it.

#### Scenario: Unknown backup
- **WHEN** a restore start names a backup that does not exist
- **THEN** one entry with the outcome `denied` names the backup ID
