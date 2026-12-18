# start-input-checks Specification

## Purpose
The start-input checks capability covers what the server and the SQLite store refuse at start: a bool environment variable with an unknown value, and a database file with more than one hard link. The refusal names the variable or the path.

## Requirements

### Requirement: A bad bool variable stops the start

The server SHALL refuse a bool environment variable with a value that `strconv.ParseBool` does not accept, and the error SHALL name the variable.

#### Scenario: Unknown value
- **WHEN** `DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE` is `yes`
- **THEN** the start fails with an error that names the variable and the accepted values

### Requirement: A hard-linked database file is refused

The SQLite store SHALL refuse a database, `-wal` or `-shm` file with more than one hard link, also when the operator allowed a wide file mode.

#### Scenario: Second link
- **WHEN** the database file has a second hard link in another directory
- **THEN** the store refuses to open it with an error that names the path and the link count
