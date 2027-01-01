## ADDED Requirements

### Requirement: No backup starts before the checks of a restore end

From the swap of a restore to the end of its checks, the server SHALL refuse the start of a backup. The refusal SHALL name the restore. The server SHALL decide in the transaction that starts the backup, and SHALL write one audit entry with the outcome denied.

#### Scenario: Start during the checks

- **WHEN** an operator starts a backup after the swap and before the end of the checks
- **THEN** the server answers 409 with the code `backup.restore-unchecked` and the ID of the restore, starts no backup, and writes one denied audit entry

#### Scenario: Start before the swap

- **WHEN** a restore runs and its swap did not commit
- **THEN** the server starts the backup as without a restore

#### Scenario: The mark cannot be read

- **WHEN** the read of the mark fails with an error
- **THEN** the server starts no backup

### Requirement: A backup of data that is not checked has a mark

A backup whose export read live data that did not pass the checks of a restore SHALL have the ID of that restore as its mark. The server SHALL read the mark in the snapshot of the export. The mark SHALL be in the row, the API, the CLI and the manifest. The backup SHALL NOT wait for the restore.

#### Scenario: Backup after failed checks

- **WHEN** the checks of a restore failed after the swap and an operator runs a backup
- **THEN** the backup succeeds with the mark of that restore

#### Scenario: Attempt that starts again after the swap

- **WHEN** a backup starts before the swap, its worker stops, and another worker exports after the swap and before the end of the checks
- **THEN** the backup ends with the mark, and no attempt waits for the restore

#### Scenario: Export from before the swap

- **WHEN** the export of a backup reads its snapshot before the swap and the backup ends after it
- **THEN** the backup has no mark

#### Scenario: Backup before a new restore

- **WHEN** the live data has the mark and an operator starts a new restore
- **THEN** the backup that the server makes before that restore has the mark

### Requirement: The mark of a backup is permanent

The end of "not checked" SHALL NOT change the mark of a backup that exists. After a new restore passed its checks, or after an administrator left maintenance mode with the ID of the restore, a new backup SHALL have no mark.

#### Scenario: Leave with the ID

- **WHEN** an administrator leaves maintenance mode with the ID of the restore and then runs a backup
- **THEN** the new backup has no mark, the earlier backup keeps its mark, and the audit entry of the leave names the administrator

### Requirement: The mark in a manifest is a claim

The server SHALL accept only an absent mark or a valid restore ID in a manifest, and SHALL use it as text only. A restore of a marked backup SHALL be possible, and its answer SHALL show the mark.

#### Scenario: Hostile mark

- **WHEN** a manifest has a mark with a control character, a path or a text that is too long
- **THEN** the restore stops with `backup.corrupt` before it changes live data, and no output shows the text

#### Scenario: Restore of a marked backup

- **WHEN** an operator restores a marked backup
- **THEN** the CLI prints the text of the mark before the start, and the answer of the restore names the restore of the mark

### Requirement: The last good backup has no mark

`opendustpan doctor` SHALL NOT count a marked backup as the last successful backup.

#### Scenario: Only the newest backup has a mark

- **WHEN** the newest backup has a mark and the last backup without a mark ended more than 25 hours ago
- **THEN** the check warns and gives the age of the backup without a mark

### Requirement: The backup command can wait for a restore

With `--wait-for-restore`, `opendustpan backup` SHALL wait at most the given time for the end of the refusal and SHALL then start one backup. The exit code SHALL be 3 when the time passed with no backup, and 4 when the backup has the mark.

#### Scenario: Restore passes its checks

- **WHEN** the start is refused and the checks pass before the limit
- **THEN** the command makes one backup and ends with exit code 0

#### Scenario: Limit passes

- **WHEN** the restore still runs at the limit
- **THEN** the command starts no backup, names the restore, and ends with exit code 3

#### Scenario: Checks of the restore fail

- **WHEN** the start is refused and the checks then fail
- **THEN** the command makes one marked backup, prints its ID and the mark, and ends with exit code 4

#### Scenario: Limit that is not valid

- **WHEN** the value of the flag is 0, negative or above 24 hours
- **THEN** the command sends no request and names the allowed values
