# change-order-core Specification

## Purpose
The domain values of a change order: one record for a change to many units of one namespace. This capability covers the checks of a new or stored change order, the one table of transitions, the rules of agents, the close by an author and the expiry of an idle change order. It stops at the values: the store, the routes and the audit entries are in other capabilities.

## Requirements

### Requirement: Valid change order values only

The system SHALL make a change order value only through a constructor that checks the title, the description, the creator and the units, and SHALL refuse each bad field with `ErrInvalid`.

#### Scenario: Unit of another namespace

- **WHEN** a caller builds a change order in namespace `acme` with a unit of namespace `beta`
- **THEN** the constructor returns an error that wraps `ErrInvalid` and names the unit

#### Scenario: Title with a control character

- **WHEN** a caller builds a change order whose title holds a newline
- **THEN** the constructor returns an error that wraps `ErrInvalid` and names the title

#### Scenario: Too many units

- **WHEN** a caller builds a change order with 101 units
- **THEN** the constructor returns an error that wraps `ErrInvalid`

#### Scenario: Damaged stored row

- **WHEN** an adapter rebuilds a stored change order whose title has 201 characters
- **THEN** the rebuild returns an error that wraps `ErrInvalid`, and the adapter serves no value

### Requirement: One table of transitions

The system SHALL decide each change of state with one table, SHALL refuse a pair that the table does not hold with `ErrTransition`, and SHALL refuse each event on a terminal state with `ErrFinished`.

#### Scenario: Close while applying

- **WHEN** the event `close` arrives on a change order in `applying`
- **THEN** the table returns `ErrApplying`, and the state stays `applying`

#### Scenario: Event on a terminal state

- **WHEN** the event `expire` arrives on a change order in `closed`
- **THEN** the table returns `ErrFinished`

#### Scenario: Unknown event

- **WHEN** an event that the table does not know arrives on a change order in `planning`
- **THEN** the table returns `ErrTransition`

### Requirement: Agents never create or close

The system SHALL refuse a create and a close by an actor with the kind `agent` or with an agent reference, with `ErrAgentDenied`, and SHALL refuse each method that the check does not know.

#### Scenario: Agent creates

- **WHEN** an actor with an agent reference asks to create a change order
- **THEN** the check returns `ErrAgentDenied`

#### Scenario: Unknown method

- **WHEN** the check gets a method that its table does not hold
- **THEN** the check returns `ErrAgentDenied`

### Requirement: Only an author closes

The system SHALL refuse a close by a principal that is not an author with `ErrNotAuthor`, and a close with no reason with `ErrReasonRequired`.

#### Scenario: Same subject, other principal

- **WHEN** a person whose subject equals the subject of the creator, but whose stable principal ID is another, closes the change order
- **THEN** the close returns `ErrNotAuthor`

#### Scenario: Close by another person

- **WHEN** a person who did not create the change order closes it
- **THEN** the close returns `ErrNotAuthor`, and the change order does not change

### Requirement: Expiry of idle change orders

The system SHALL end a change order that is not terminal and not `applying` as `expired` only when it saw no write for 30 days.

#### Scenario: Recent write

- **WHEN** the expiry runs on a change order that saw a write 29 days ago
- **THEN** the expiry returns `ErrTransition`, and the change order does not change
