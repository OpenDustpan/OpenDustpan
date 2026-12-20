## ADDED Requirements

### Requirement: The SQLite store checks each file that SQLite opens

The SQLite store SHALL open each named file of a database through a VFS that checks the open file by its descriptor, with the rules of the path checks: a regular file, one hard link, and a mode that only the owner can access unless the operator allowed a wide mode. A refused file SHALL be closed before SQLite reads it, and the open SHALL fail with `ErrFileMode`. A DSN that selects another VFS SHALL be refused.

#### Scenario: File swapped after the path check
- **WHEN** another process puts a file that group or other users can read at the database path after the path check passed and before SQLite opens the file
- **THEN** the open fails with `ErrFileMode` and SQLite reads nothing from that file

#### Scenario: DSN selects another VFS
- **WHEN** a caller of the private openers passes a DSN with `vfs=os`
- **THEN** the open fails with `ErrFileMode`
