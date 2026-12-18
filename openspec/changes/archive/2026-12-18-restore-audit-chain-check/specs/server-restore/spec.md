## ADDED Requirements

### Requirement: Restore checks the audit chain before the swap

A restore SHALL walk the hash chain of each scope of the staged audit log before the swap, and SHALL refuse the backup as corrupt when a hash does not match the fields of its entry, a previous hash does not match the entry before it, or a sequence is missing. A scope without a chain SHALL be valid only when its first entry comes after a hashed change of the chain to off in the scope `@server` of the same log.

#### Scenario: Altered audit row
- **WHEN** a backup holds an audit entry whose subject differs from the subject that its hash covers
- **THEN** the restore fails with an error that names the scope and the sequence, and no live row changes

#### Scenario: Removed audit row
- **WHEN** a backup lacks an audit entry between two entries of the same scope
- **THEN** the restore fails as corrupt before the swap

#### Scenario: Scope after the chain went off
- **WHEN** the staged log holds a hashed change of the chain to off, and a scope whose entries hold no hash begins after it
- **THEN** the check accepts the scope
