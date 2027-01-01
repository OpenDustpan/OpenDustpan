## ADDED Requirements

### Requirement: A restore compares the backup with the live data

The server SHALL count changes since the backup and stops set since the backup, including differences preserved by ADR 461. The comparison SHALL contain only aggregate counts by kind. The counts SHALL NOT stop a restore.

#### Scenario: Check-only restore after a delete
- **WHEN** a person deletes an output sharing rule after the backup and an operator starts a check-only restore of that backup
- **THEN** the check counts one ended sharing rule without reactivating it or changing live data

#### Scenario: A stop set after the backup
- **WHEN** a person sets a freeze after the backup and an operator restores that backup
- **THEN** the answer has `freezes` with `setSinceBackup` 1 and the surviving namespace keeps the freeze without a warning of lost protection

#### Scenario: An object disappears
- **WHEN** a restore removes an object that holds a manual lock
- **THEN** the lock disappears with its object and the comparison still counts the difference

#### Scenario: Nothing differs
- **WHEN** no record of a compared kind changed since the backup
- **THEN** each compared kind has two zeros

#### Scenario: A table that the restore keeps
- **WHEN** a restore keeps the access tables
- **THEN** the answer has no line for access tokens, grants or another kind of the access tables

### Requirement: The swap counts again

The server SHALL count again in the swap transaction before preservation changes the staged rows. The final comparison SHALL hold only the swap counts.

#### Scenario: The live data changes after the check
- **WHEN** a person deletes a second sharing rule after the check of the server and before the swap
- **THEN** the final answer has `takenAt` `swap` and `endedSinceBackup` 2

#### Scenario: An access that ended in maintenance mode
- **WHEN** an administrator revokes an access token in maintenance mode during a restore that replaces the access tables
- **THEN** the token stays revoked and the swap counts it as ended since the backup

### Requirement: No comparison without live data

When the installation never held a namespace and no earlier restore replaced its data, the server SHALL say that a comparison is not possible, and SHALL NOT give a count.

#### Scenario: Restore into an empty installation
- **WHEN** an operator restores a backup into an empty installation
- **THEN** the answer has the state `no-live-data` and no kind, also no kind with a zero

### Requirement: The comparison does not load the records

The server SHALL count the records in the database. The memory that the comparison needs SHALL NOT grow with the number or the size of the records.

#### Scenario: A list value that is too long
- **WHEN** a changed backup holds an IP allowlist value above the length of a full list
- **THEN** the server skips the oversized value and only warns about lockout if the effective installation list excludes the caller

### Requirement: The comparison shows both directions of an IP allowlist

The server SHALL compare live and backup address ranges in each applicable scope and count both directions without showing addresses. It SHALL retain the live switch and lists, including the live list of a token on both sides.

#### Scenario: The live list is wider
- **WHEN** somebody adds a range to the list of the installation after the backup
- **THEN** the check-only answer has the scope `installation` with `liveAllowsMore` 1 and `backupAllowsMore` 0

#### Scenario: The live list is narrower
- **WHEN** somebody takes a range off the list of a namespace after the backup
- **THEN** the check-only answer has the scope `namespace` with `liveAllowsMore` 0 and `backupAllowsMore` 1

#### Scenario: Other text, same ranges
- **WHEN** the backup holds `10.0.0.0/8` and the live list holds `10.0.0.0/9` and `10.128.0.0/9`
- **THEN** both counts are 0

#### Scenario: Somebody emptied the list of a namespace
- **WHEN** the backup holds `10.0.0.0/8` for a namespace, the live list of the namespace is empty, and the switch is on in both
- **THEN** the empty list counts as all addresses, and the check-only answer has the scope `namespace` with `liveAllowsMore` 1 and `backupAllowsMore` 0

#### Scenario: The switch is on only in the live data
- **WHEN** somebody turns the lists on after the backup
- **THEN** the check-only answer has the scope `installation` with `backupAllowsMore` 1

### Requirement: Count collection differences

The server SHALL compare collection IDs for each common stack and workspace and count mismatches at check and swap. The unit SHALL stay in its live collection.

#### Scenario: A restore that replaces the access tables
- **WHEN** somebody moves a workspace to another collection after the backup, and a site administrator restores the backup and replaces the access tables
- **THEN** the membership is quarantined in the live collection, no backup grant through it applies, the restricted repair list names the workspace and both comparisons count one mismatch

#### Scenario: Keep access tables
- **WHEN** a restore keeps access tables and the backup lacks the current collection
- **THEN** the server carries over that collection with its live grants and counts the mismatch

### Requirement: The check warns about an IP allowlist that shuts people out

Before a restore replaces the data, the server SHALL compare the IP allowlist that applies after the restore with the live list and with the address of the caller. A warning SHALL name the start option `--ip-allowlists=false`. The server SHALL give at most one of these warnings, and none when the lists do not apply after the restore.

#### Scenario: No address in common
- **WHEN** the live list and the list of the backup are both on and have no address in common
- **THEN** the comparison reports both directions, the live list stays in effect and the backup causes no lockout warning

#### Scenario: The list of the backup does not hold the caller
- **WHEN** the two lists have an address in common, and the list of the backup is on and does not hold the address of the caller
- **THEN** a caller allowed by the live list stays allowed and receives no warning

#### Scenario: The live list is off
- **WHEN** the live switch is off, and the list of the backup is on and does not hold the address of the caller
- **THEN** the live switch stays off and no warning appears

#### Scenario: The operator turned the lists off
- **WHEN** the server runs with `--ip-allowlists=false`
- **THEN** the answer has none of these warnings

### Requirement: The audit log holds the comparison

For each restore that replaced the data, the server SHALL write one audit entry with the state, the kinds and the counts. The entry SHALL hold no name, ID or value of a compared record.

#### Scenario: Entry of a restore
- **WHEN** a restore keeps one trigger disabled after a change since the backup
- **THEN** the log has one entry `restore:compare-with-live-data` with the kind `triggers` and the count 1

#### Scenario: Check-only restore
- **WHEN** a check-only restore ends
- **THEN** the log has no such entry
