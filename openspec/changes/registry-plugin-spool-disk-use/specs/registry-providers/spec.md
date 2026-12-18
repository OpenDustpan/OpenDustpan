## ADDED Requirements

### Requirement: Document the disk use of the download spools

The reference of the setting that bounds the download spools SHALL state the largest total disk use of the spools as the number of slots times the largest file size, and the value for the default.

#### Scenario: Operator reads the reference
- **WHEN** An operator reads the row of `--max-plugin-spools` in the configuration reference.
- **THEN** The row states that the spools hold up to 4 GiB with the default of 8 slots.
