## ADDED Requirements

### Requirement: Principal namespace is a foreign key

The store SHALL hold the namespace of a principal as a nullable column `namespace_id` with a foreign key to the stable ID of the namespaces table. A principal of the installation SHALL have a NULL namespace ID. A principal of a namespace SHALL hold the ID of a namespace that exists. The store SHALL refuse a row that holds another value, a namespace name included. The store SHALL refuse the delete of a namespace row that a principal names.

#### Scenario: Principal of a missing namespace

- **WHEN** a row is written to `principals` with a namespace ID that has no row in `namespaces`, or with the name of a namespace
- **THEN** the database refuses the row

#### Scenario: Principal of the installation

- **WHEN** a principal of the installation is created through the port
- **THEN** the stored namespace ID is NULL
- **AND** the principal reads back with an empty namespace

#### Scenario: Principal of a namespace

- **WHEN** a service principal of an existing namespace is created through the port
- **THEN** the principal reads back with that namespace

#### Scenario: Rename of a namespace

- **WHEN** a namespace that holds a principal is renamed
- **THEN** the principal reads back with the new name

#### Scenario: Name of a missing namespace

- **WHEN** a write of a principal names a namespace that does not exist
- **THEN** the write changes no principal, and no principal of the installation

#### Scenario: Delete of a namespace that holds a principal

- **WHEN** the row of a namespace that a principal names is deleted
- **THEN** the database refuses the delete

#### Scenario: Restore keeps a principal of an old namespace ID

- **WHEN** a restore keeps a principal whose namespace ID the staged backup does not hold, also when the backup holds a namespace of the same name
- **THEN** the restore stops with the access mismatch error
