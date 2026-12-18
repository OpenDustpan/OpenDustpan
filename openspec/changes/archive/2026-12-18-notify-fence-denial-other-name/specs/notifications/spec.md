## ADDED Requirements

### Requirement: A fence of another namespace writes a denial entry

A write of a notification row with the fence of a namespace other than the namespace of the row SHALL be refused, SHALL change nothing, and SHALL write one denial entry to the audit log, in the scope that the fence names. The SQLite store and the PostgreSQL store SHALL both do this. An append SHALL match a scope by its ID, never by its display name. A staged backup row whose scope is a namespace name and not a namespace ID SHALL make the backup corrupt.

#### Scenario: Fence of another live namespace
- **GIVEN** namespaces `acme` and `other`, and a sink of `acme`
- **WHEN** a write of the sink uses the fence of `other`
- **THEN** the write is refused as an unknown row and one denial entry is written in the scope of `other`

#### Scenario: Append with a renamed scope
- **WHEN** an append names the scope ID of `acme` with another display name
- **THEN** the notification is stored under that ID

#### Scenario: Append with another ID
- **WHEN** an append names the name of `acme` with the ID of another scope
- **THEN** the append is refused with `ErrInvalid` and stores nothing

#### Scenario: Staged row keyed by a name
- **WHEN** a staged notification or subscription has the scope `acme`, the name of a live namespace
- **THEN** the restore check refuses the backup as corrupt
