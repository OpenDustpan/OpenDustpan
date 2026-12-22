# change-order-store Specification

## Purpose
The storage of change orders in SQLite and PostgreSQL behind one port and one conformance suite. This capability covers the fenced writes with their audit entries, the limits of open change orders, the rebuild of each stored row through the domain checks, the pages of a list and the backup of the namespace. It stops at the store: the actions, the routes and the expiry schedule are in other capabilities.

## Requirements

### Requirement: Fenced writes with audit entries

The system SHALL refuse a zero fence, a fence of another namespace and a stale fence on each write of a change order, SHALL refuse an audit entry of another namespace and a unit ID that is not in the inventory of the namespace, and SHALL change nothing on an error.

#### Scenario: Close with the fence of another namespace

- **WHEN** a caller closes a change order of `acme` with the fence of `beta`
- **THEN** the store returns `ErrNotFound`, and the change order and the audit log do not change

#### Scenario: Create with the fence of another namespace

- **WHEN** a caller creates a change order of `acme` with the fence of `beta`
- **THEN** the store returns `ErrInvalid`, and stores nothing

#### Scenario: Unit ID of another namespace

- **WHEN** a caller creates a change order in `acme` with the unit ID of a stack of the namespace `beta`
- **THEN** the store returns `ErrInvalid` and stores nothing

#### Scenario: Deleted unit

- **WHEN** a caller creates a change order in `acme` with the unit ID of a deleted stack of `acme` that still has an inventory row
- **THEN** the store returns `ErrInvalid` with the message of an unknown unit ID and stores nothing

#### Scenario: Expiry after a close

- **WHEN** an expiry runs with the version that a list read before a close of the same change order
- **THEN** the expiry checks the version that its own transaction reads, the change order stays closed, and the audit log has no expiry entry

#### Scenario: Expiry with the fence of another namespace

- **WHEN** a caller expires an idle change order of `acme` with the fence of `beta`
- **THEN** the store returns `ErrNotFound` and the change order does not change

#### Scenario: Close and expiry at the same time

- **WHEN** a close and an expiry of the same change order run at the same time on PostgreSQL
- **THEN** the change order has one terminal state, and the audit log has one entry for it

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

- **WHEN** a stored row holds a title with a newline, which the schema takes and the domain checks refuse
- **THEN** a read of that change order returns `ErrInvalid`, and returns no title

### Requirement: Pages of change orders

The system SHALL list change orders in pages of 1 to 100, and SHALL refuse a page size above 100 a page token that the store did not make, and a page token of another namespace with `ErrInvalid`.

#### Scenario: Forged page token

- **WHEN** a caller lists change orders with a page token that does not parse as a token of the store
- **THEN** the store returns `ErrInvalid`

#### Scenario: Page token of another namespace

- **WHEN** a caller lists change orders of `beta` with a page token from a list of `acme`
- **THEN** the store returns `ErrInvalid`

### Requirement: Change orders in the backup of the namespace

The system SHALL hold the change orders of a namespace in the backup of that namespace, SHALL restore them with the same values, and SHALL key each change order by the stable namespace ID, so a namespace made again under the same name never sees the change orders of the old namespace.

#### Scenario: Backup and restore

- **WHEN** an operator takes a backup of namespace `acme` with one open change order and restores it
- **THEN** a read of that change order gives the same title, units, state and version

#### Scenario: Namespace made again under the same name

- **WHEN** an operator makes the namespace `acme` again after the old `acme` had one open change order, and lists change orders of the new `acme`
- **THEN** the list holds no change order of the old namespace
