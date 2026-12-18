## ADDED Requirements

### Requirement: Principal namespace is a foreign key

The store SHALL hold the namespace of a principal as a nullable column with a foreign key to the namespaces table. A principal of the installation SHALL have a NULL namespace. A principal of a namespace SHALL name a namespace that exists. The store SHALL refuse a row that names another value.

#### Scenario: Principal of a missing namespace

- **WHEN** a row is written to `principals` with a namespace that has no row in `namespaces`
- **THEN** the database refuses the row

#### Scenario: Principal of the installation

- **WHEN** a principal of the installation is created through the port
- **THEN** the stored namespace is NULL
- **AND** the principal reads back with an empty namespace

#### Scenario: Principal of a namespace

- **WHEN** a service principal of an existing namespace is created through the port
- **THEN** the principal reads back with that namespace
