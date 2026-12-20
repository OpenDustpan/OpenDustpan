# start-input-checks Specification

## Purpose
The start-input checks capability covers what the server and the SQLite store refuse at start: a bool environment variable with an unknown value, and a database file with more than one hard link. The refusal names the variable or the path.

## Requirements

### Requirement: A bad bool variable stops the start

The server SHALL refuse a bool environment variable with a value that `strconv.ParseBool` does not accept, and the error SHALL name the variable.

#### Scenario: Unknown value
- **WHEN** `DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE` is `yes`
- **THEN** the start fails with an error that names the variable and the accepted values

### Requirement: Every command refuses a bad bool variable

Each command of the binary SHALL refuse a bool environment variable that its settings declare when the variable holds a value that is not a bool. The command SHALL stop before it sends a request or opens a store. The error SHALL wrap `cli.ErrBadBool` and name the variable, and SHALL NOT hold the value.

#### Scenario: Client command
- **WHEN** `DUSTPAN_ALLOW_TLS12` is `maybe` and an operator runs `opendustpan backup --server <url>`
- **THEN** the command fails with an error that names `DUSTPAN_ALLOW_TLS12`, and it sends no request

#### Scenario: Host command
- **WHEN** `DUSTPAN_DISABLE_HOST_RECOVERY` is `maybe` and an operator runs `opendustpan host create-temp-admin`
- **THEN** the command fails with an error that names the variable and not the value, and it opens no store

### Requirement: A hard-linked database file is refused

The SQLite store SHALL refuse a database, `-wal` or `-shm` file with more than one hard link, also when the operator allowed a wide file mode.

#### Scenario: Second link
- **WHEN** the database file has a second hard link in another directory
- **THEN** the store refuses to open it with an error that names the path and the link count

### Requirement: The SQLite store checks each file that SQLite opens

The SQLite store SHALL open each named file of a database through a VFS that checks the open file by its descriptor, with the rules of the path checks: a regular file, one hard link, and a mode that only the owner can access unless the operator allowed a wide mode. A refused file SHALL be closed before SQLite reads it, and the open SHALL fail with `ErrFileMode`. A DSN that selects another VFS SHALL be refused.

#### Scenario: File swapped after the path check
- **WHEN** another process puts a file that group or other users can read at the database path after the path check passed and before SQLite opens the file
- **THEN** the open fails with `ErrFileMode` and SQLite reads nothing from that file

#### Scenario: DSN selects another VFS
- **WHEN** a caller of the private openers passes a DSN with `vfs=os`
- **THEN** the open fails with `ErrFileMode`
