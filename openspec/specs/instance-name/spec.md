# instance-name Specification

## Purpose
An operator can give each server process a stable instance name, so a process that starts again after a crash replaces its own version row. The capability covers the flag, its allowlist and the row that the name keys. It does not expire a row: an administrator still deletes the row of a process that does not start again, and the instance ID of each start stays the owner of the claims and the leases.

## Requirements

### Requirement: A stable instance name keys the version row

The server SHALL accept an optional instance name through `--instance-name` (`DUSTPAN_INSTANCE_NAME`, file key `instance-name`). When it is set, the version row of the process SHALL use the name as its ID, so a start with the same name replaces the row of an earlier start. When it is empty, the version row SHALL use the instance ID of the start.

#### Scenario: Restart after a crash with the same name
- **WHEN** a server with the instance name `server-a` stops with SIGKILL and starts again with the same name
- **THEN** `GET /api/server/instances` lists one row, with the ID `server-a`

#### Scenario: No name
- **WHEN** a server starts with no instance name
- **THEN** its version row uses the instance ID of the start

### Requirement: The instance ID stays new at each start

The instance ID SHALL stay new at each start, also when an instance name is set. It SHALL stay the subject of the audit entries of the process, the owner of its claims and the holder of its leases, so a crash counts as a new owner.

#### Scenario: Name set
- **WHEN** a server starts with the instance name `server-a`
- **THEN** its start log shows a new `instance_id` and the `version_row_id` `server-a`

### Requirement: The instance name is an allowlist

A name SHALL have 1 to 64 lowercase letters, digits, dots and dashes, SHALL start and end with a letter or a digit, and SHALL NOT start with `ins-`. The `serve` flag check, `NewServer` and the store SHALL each refuse a name outside the allowlist. A refusal SHALL NOT change the value, and the flag error SHALL name the flag and the variable without the value.

#### Scenario: Hostile name at the flag
- **WHEN** `opendustpan serve` starts with `--instance-name` that holds an upper-case letter, a space, a slash, a control character or the prefix `ins-`
- **THEN** the start stops before the database opens, and the error names `--instance-name` and `DUSTPAN_INSTANCE_NAME`

#### Scenario: Hostile name at the server
- **WHEN** a program calls `NewServer` with `WithInstanceName` and a name outside the allowlist
- **THEN** `NewServer` returns an error that wraps `ErrInvalidOption`
