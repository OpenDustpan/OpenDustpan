# restore-staging-cleanup Specification

## Purpose

A restore cleans up after itself: the staged files of the SQLite store, their guard files and the empty directories of the temporary blob keys go away when the restore ends. This capability also covers how the backup guide checks a backup that another installation made.

## Requirements

### Requirement: A restore leaves no staging file

After a restore ends, applied or check-only, the SQLite store SHALL leave no staged database file and no guard file of a staged file next to the live database. A guard file that a store holds SHALL stay.

#### Scenario: Applied restore
- **WHEN** a restore stages a backup and applies it on SQLite
- **THEN** the directory of the database holds only the database and its own sidecar files

#### Scenario: Held guard
- **WHEN** the cleanup of a staged file runs while a store holds its guard file
- **THEN** the guard file stays

### Requirement: A blob delete leaves no empty directory

The fs blob store SHALL remove each parent directory of a deleted key that the delete leaves empty, and SHALL never remove the root or the temporary directory. A put into a directory that a delete removes at the same time SHALL succeed. A put whose key a delete removes after the link SHALL succeed, and the key SHALL then hold no object.

#### Scenario: Temporary keys of a restore
- **WHEN** a restore deletes its last temporary key under `restore-tmp/<restore id>/`
- **THEN** the directory `restore-tmp/<restore id>` does not exist

#### Scenario: Delete of the key after the link
- **WHEN** a delete of the same key removes the key and its empty directory after the link of a put and before the put syncs the directory
- **THEN** the put succeeds and a get of the key returns not found

#### Scenario: Directory removed before the open
- **WHEN** the directory of the key is removed after the put made it and before the put opened it
- **THEN** the put makes the directory again and the key holds the object

#### Scenario: Prune during the directory steps of a put
- **WHEN** a delete of the same store prunes while a put is between the creation of its directory and its link
- **THEN** the prune waits until the link lands

### Requirement: The guide names the check of a copied backup

The backup guide SHALL say that `opendustpan backup check` reads the record of the backup, and that a backup copied to another installation is checked with `opendustpan restore --backup <id> --check-only`.

#### Scenario: New machine
- **WHEN** an operator copies a backup to the target of a new installation
- **THEN** the guide tells the operator to check it with `opendustpan restore --backup <id> --check-only`
