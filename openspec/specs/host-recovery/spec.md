# host-recovery Specification

## Purpose

The host command `opendustpan host create-temp-admin` makes a temporary administrator straight through the database when every administrator is lost. It refuses when its result could be lost, for example while a restore runs that can replace the access tables.

## Requirements

### Requirement: No host recovery during a restore

The host command `opendustpan host create-temp-admin` SHALL refuse while a restore is in the state `checking` or `applying`, and SHALL write nothing. The error SHALL name each running restore and say to wait until the restore ends. The host issuer and the store SHALL refuse the recovery with `ErrRestoreRunning` too, and each SHALL fail closed when it cannot read the restores.

#### Scenario: Restore applies
- **WHEN** a restore is in the state `applying` and the operator runs `opendustpan host create-temp-admin --reason "qa" carol`
- **THEN** the command exits 1 with an error that names the restore and says "wait until the restore ends, then run the command again", and no principal `carol` exists

#### Scenario: Restore ended
- **WHEN** every restore is in the state `succeeded` or `failed`
- **THEN** the command makes the temporary administrator

#### Scenario: Restores cannot be read
- **WHEN** the read of the running restores fails
- **THEN** the command refuses and makes nothing

#### Scenario: Restore starts during the recovery
- **WHEN** the start of a restore has written its `checking` row and has not committed while the store transaction of a recovery reads the running restores
- **THEN** the store orders the recovery after the start, refuses it with `ErrRestoreRunning` and makes nothing
