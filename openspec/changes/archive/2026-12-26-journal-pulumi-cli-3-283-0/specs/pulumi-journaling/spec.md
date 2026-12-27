## MODIFIED Requirements

### Requirement: NegotiatedJournalVersion

The release build SHALL answer the start of a mutating Pulumi update with the highest journal version that the CLI offered and that the server supports, when the setting `disable-pulumi-journaling` is `false` and the version gate lets the CLI through.

#### Scenario: Verified CLI journals by default
- **WHEN** a Pulumi CLI from v3.250.0 to v3.283.0 starts an update with the default settings
- **THEN** the start answers a non-zero `journalVersion`, the server accepts its journal batches, and `complete` builds the checkpoint

#### Scenario: Version 2 for a CLI that offers it
- **WHEN** Pulumi CLI v3.283.0 offers journal version 2 at the start of an update
- **THEN** the start answers `journalVersion` 2

#### Scenario: CLI newer than the range
- **WHEN** Pulumi CLI v3.283.1 starts an update with the default settings
- **THEN** the start answers `journalVersion` 0 and the CLI saves checkpoints

#### Scenario: CLI outside the gate
- **WHEN** Pulumi CLI v3.200.0 starts an update with the default settings
- **THEN** the start answers `journalVersion` 0 and the CLI saves checkpoints

### Requirement: SameStateInBothModes

For each Pulumi CLI version in the verified journal list, the same program SHALL give the same normalized `stack export` with journaling on and with journaling off.

#### Scenario: Both modes
- **WHEN** the e2e step runs the same `pulumi up` with journaling on and with journaling off for v3.250.0, v3.262.0, v3.268.0 and v3.283.0
- **THEN** the two normalized exports are equal for each CLI
