## ADDED Requirements

### Requirement: The metrics show the last good backup

The server SHALL export `dustpan_backup_last_success_timestamp_seconds` with no label. Its value SHALL come from the stored backups: the end time of the newest backup that succeeded and that no restore started. The value SHALL be 0 when no such backup exists or when the read fails. A failed read SHALL count in `dustpan_backup_read_errors_total`.

#### Scenario: A restarted server
- **WHEN** a server starts and the store holds a good backup
- **THEN** the first scrape shows the end time of that backup

#### Scenario: No backup ran
- **WHEN** the store holds no good backup
- **THEN** the gauge is 0 and the alert rule of the guide fires

### Requirement: The metrics count failed backups by cause

The server SHALL count each failed backup in `dustpan_backup_failures_total` with the label `cause`, from the fixed list of causes. No label SHALL hold an ID or a name. Each cause SHALL have its series from the start of the server.

#### Scenario: A failed backup
- **WHEN** a backup fails
- **THEN** the counter of its cause rises by one
