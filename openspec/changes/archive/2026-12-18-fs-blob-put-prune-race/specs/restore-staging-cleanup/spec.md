## MODIFIED Requirements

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
