## ADDED Requirements

### Requirement: Fenced writes with audit entries

The system SHALL refuse a zero fence, a fence of another namespace and a stale fence on each write of a change order, SHALL refuse an audit entry of another namespace, and SHALL change nothing on an error.

#### Scenario: Close with the fence of another namespace

- **WHEN** a caller closes a change order of `acme` with the fence of `beta`
- **THEN** the store returns `ErrNotFound`, and the change order and the audit log do not change

#### Scenario: Create with the fence of another namespace

- **WHEN** a caller creates a change order of `acme` with the fence of `beta`
- **THEN** the store returns `ErrInvalid`, and stores nothing

#### Scenario: Stale fence

- **WHEN** a caller creates a change order with a fence of an old generation of the namespace
- **THEN** the store returns `namespace.ErrFenced`, and stores nothing

#### Scenario: Audit entry of another namespace

- **WHEN** a caller creates a change order of `acme` with an audit entry that names `beta`
- **THEN** the store returns `ErrInvalid`, and stores nothing

### Requirement: Limits of open change orders

The system SHALL refuse a create above 1,000 change orders that are not terminal in one namespace, or above 16 for one unit, with `ErrLimit`, and SHALL count them in the transaction of the create.

#### Scenario: Seventeenth open change order for one unit

- **WHEN** a caller creates a change order for unit `net` that is already in 16 open change orders
- **THEN** the store returns `ErrLimit`, and stores nothing

### Requirement: Stored rows pass the domain checks

The system SHALL rebuild each stored change order through the domain checks, and SHALL serve no part of a row that fails them.

#### Scenario: Damaged row

- **WHEN** a stored row holds a title of 201 characters
- **THEN** a read of that change order returns `ErrInvalid`, and returns no title

### Requirement: Pages of change orders

The system SHALL list change orders in pages of 1 to 100, and SHALL refuse a page size above 100 and a page token that the store did not make with `ErrInvalid`.

#### Scenario: Forged page token

- **WHEN** a caller lists change orders with a page token that the store did not make
- **THEN** the store returns `ErrInvalid`

### Requirement: Change orders in the backup of the namespace

The system SHALL hold the change orders of a namespace in the backup of that namespace, and SHALL restore them with the same values.

#### Scenario: Backup and restore

- **WHEN** an operator takes a backup of namespace `acme` with one open change order and restores it
- **THEN** a read of that change order gives the same title, units, state and version
