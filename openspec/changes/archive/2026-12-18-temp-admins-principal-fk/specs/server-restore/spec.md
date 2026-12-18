## ADDED Requirements

### Requirement: A temporary administrator names a principal that exists

The table `temp_admins` SHALL hold a foreign key from `principal_id` to `principals`, in the SQLite and the PostgreSQL schema. A restore that replaces the access tables SHALL refuse a backup with a `temp_admins` row whose principal the backup does not hold, and SHALL change nothing.

#### Scenario: Insert of a row with no principal
- **WHEN** a write inserts a `temp_admins` row for a principal ID that no principal has
- **THEN** the database refuses the row with a foreign key failure

#### Scenario: Backup with a dangling row
- **WHEN** a restore with `server:restore-access` gets a backup whose `temp_admins` row names a principal that the backup does not hold
- **THEN** the restore refuses the backup and the live data stays
