## ADDED Requirements

### Requirement: A restore compares the backup with the live data

Before a restore replaces the data, the server SHALL count, for each kind of record that the restore replaces, the records that ended or changed since the backup and the stops that somebody set since the backup. The answer SHALL hold the kinds and the counts, and no name, ID or value of a record. The counts SHALL NOT stop the restore.

#### Scenario: Check-only restore after a delete
- **WHEN** a person deletes an output sharing rule after the backup and an operator starts a check-only restore of that backup
- **THEN** the answer has the kind `output-sharing-rules` with `endedSinceBackup` 1, the warning `restored-ended-records`, and `takenAt` `check`, and the live data is unchanged

#### Scenario: A stop set after the backup
- **WHEN** a person sets a freeze after the backup and an operator restores that backup
- **THEN** the answer has the kind `freezes` with `setSinceBackup` 1 and the warning `restored-without-stops`, and the restore succeeds

#### Scenario: Nothing differs
- **WHEN** no record of a compared kind changed since the backup
- **THEN** the answer has each compared kind with two zeros and none of the two warnings

#### Scenario: A table that the restore keeps
- **WHEN** a restore keeps the access tables
- **THEN** the answer has no line for access tokens, grants or another kind of the access tables

### Requirement: The swap counts again

The server SHALL count again in the transaction that replaces the data, after each step that keeps an end from the live data. The answer SHALL then hold only these counts.

#### Scenario: The live data changes after the check
- **WHEN** a person deletes a second sharing rule after the check of the server and before the swap
- **THEN** the final answer has `takenAt` `swap` and `endedSinceBackup` 2

#### Scenario: An access that ended in maintenance mode
- **WHEN** an administrator revokes an access token in maintenance mode during a restore that replaces the access tables
- **THEN** the token stays revoked and does not count

### Requirement: No comparison without live data

When the installation never held a namespace and no earlier restore replaced its data, the server SHALL say that a comparison is not possible, and SHALL NOT give a count.

#### Scenario: Restore into an empty installation
- **WHEN** an operator restores a backup into an empty installation
- **THEN** the answer has the state `no-live-data` and no kind, also no kind with a zero

### Requirement: The comparison does not load the records

The server SHALL count the records in the database. The memory that the comparison needs SHALL NOT grow with the number or the size of the records.

#### Scenario: A list value that is too long
- **WHEN** a changed backup holds an IP allowlist value above the length of a full list
- **THEN** the server does not read the value, treats the list as one that does not decode, and gives the warning `ip-allowlist-excludes-everyone` when the switch is on after the restore

### Requirement: The check warns about an IP allowlist that shuts people out

Before a restore replaces the data, the server SHALL compare the IP allowlist that applies after the restore with the live list and with the address of the caller. A warning SHALL name the start option `--ip-allowlists=false`. The server SHALL give at most one of these warnings, and none when the lists do not apply after the restore.

#### Scenario: No address in common
- **WHEN** the live list and the list of the backup are both on and have no address in common
- **THEN** the check-only answer has the warning `ip-allowlist-no-common-address`

#### Scenario: The list of the backup does not hold the caller
- **WHEN** the two lists have an address in common, and the list of the backup is on and does not hold the address of the caller
- **THEN** the check-only answer has the warning `ip-allowlist-excludes-caller`

#### Scenario: The live list is off
- **WHEN** the live switch is off, and the list of the backup is on and does not hold the address of the caller
- **THEN** the check-only answer has the warning `ip-allowlist-excludes-caller`, and not `ip-allowlist-no-common-address`

#### Scenario: The operator turned the lists off
- **WHEN** the server runs with `--ip-allowlists=false`
- **THEN** the answer has none of these warnings

### Requirement: The audit log holds the comparison

For each restore that replaced the data, the server SHALL write one audit entry with the state, the kinds and the counts. The entry SHALL hold no name, ID or value of a compared record.

#### Scenario: Entry of a restore
- **WHEN** a restore replaced the data and one trigger works again
- **THEN** the log has one entry `restore:compare-with-live-data` with the kind `triggers` and the count 1

#### Scenario: Check-only restore
- **WHEN** a check-only restore ends
- **THEN** the log has no such entry
