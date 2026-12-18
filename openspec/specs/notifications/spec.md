# notifications Specification

## Purpose
The server sends notifications about events to destinations that an operator sets. This capability covers how a refused redelivery counts against the shared denial limiter. It does not cover the senders or the destination settings.

## Requirements

### Requirement: Repeated redeliver refusals go through the denial limiter

When the server refuses a redeliver at the limit or too soon, it SHALL record the refusal through the shared denial limiter: the first refusal of a key (principal, action, object kind, scope) in the window writes one denied entry, and later refusals of that key are counted and reported with the next entry.

#### Scenario: N identical refusals
- **WHEN** one person sends N redelivers of one delivery that are refused at the limit in one window
- **THEN** the audit log holds one denied entry for them, and the next entry of that key carries a count of N-1

#### Scenario: Another key
- **WHEN** another person, or a delivery of another namespace, is refused in the same window
- **THEN** that refusal writes its own denied entry

### Requirement: A notification row is scoped by the namespace ID
The server SHALL key each notification row by the namespace ID of its
namespace. The rows are the sinks, the sink secrets, the sink references, the
notifications, the sequences, the cursors, the subscriptions and the
deliveries. A row of the installation SHALL keep the scope `@server`. The server
SHALL NOT key a notification row by a namespace name. The namespace name SHALL
stay a label in the API answers, the webhook payload and the chat message.

#### Scenario: A namespace is made again under the same name
- **GIVEN** namespace `shop` with a sink and a subscription
- **WHEN** `shop` is deleted and a new namespace named `shop` is created
- **THEN** the new namespace lists no sink and no subscription, and the old rows keep the old namespace ID and reach no new namespace

#### Scenario: A live namespace keeps its rows
- **GIVEN** namespace `shop` with a sink and a subscription
- **WHEN** a client lists the sinks and the subscriptions of `shop`
- **THEN** both lists hold the rows of `shop`

#### Scenario: The installation scope stays apart
- **GIVEN** a sink of the scope `@server`
- **WHEN** a client lists the sinks of any namespace
- **THEN** the list holds no sink of `@server`

#### Scenario: The answers show the name
- **GIVEN** namespace `shop` with a sink and a subscription
- **WHEN** a client reads the sink or the subscription, and a webhook sink sends a notification
- **THEN** the `namespace` field and the webhook `scope` text are `shop`, not the namespace ID

#### Scenario: The secret scope keeps the name
- **GIVEN** namespace `shop` with a sink that has a sealed value
- **WHEN** the server stores the sealed sink value in the secret store
- **THEN** the secret scope of the value is `shop`; it is the only stored value that keeps the namespace name, and it is not a row key

### Requirement: A reader refuses a scope that is not the live namespace
The server SHALL decide the read of a notification only for a scope whose
namespace ID is the ID of the live namespace of that name. When the namespace
does not exist, or its ID differs from the ID of the scope, the reader SHALL
deny the read and SHALL write one denial entry to the audit log. The reader
SHALL NOT be built without a denial writer.

#### Scenario: A scope holds the ID of an old namespace
- **GIVEN** namespace `shop` was deleted and made again, and a principal holds a grant on the new `shop`
- **WHEN** the principal reads a notification whose scope has the old ID and the name `shop`
- **THEN** the read is denied and one denial entry is written

#### Scenario: The namespace does not exist
- **GIVEN** no namespace named `shop`
- **WHEN** a principal reads a notification whose scope names `shop`
- **THEN** the read is denied and one denial entry is written

#### Scenario: The reader has no denial writer
- **WHEN** the server builds the reader with no denial writer
- **THEN** the build fails with an error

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
