## ADDED Requirements

### Requirement: The start checks the gates when an input changed

When a client starts a Pulumi update that changes state, the server SHALL evaluate the gates of `state.write` again if any input of the gate decision differs from the values of the decision at the create: the gate configuration of the stack, the actor and its groups, the collection, the labels, the target or operation, the fact document, the break-glass pass or the engine version.

#### Scenario: Freeze between create and start
- **WHEN** a person creates an update, an administrator saves a deny gate in enforce mode, and the person starts the update
- **THEN** the server answers 403 with the message of the gate and the ID of a decision record, and gives no lease

#### Scenario: Nothing changed
- **WHEN** a person creates an update and starts it with no change of an input
- **THEN** the update starts, and the server writes no second decision record

#### Scenario: Another person starts
- **WHEN** a person starts an update that another person created
- **THEN** the server evaluates the gates for the person who starts it

#### Scenario: Another operation or target
- **WHEN** the operation kind or the unit target of the start differs from the create
- **THEN** the server evaluates the gates at the start

#### Scenario: Another label or collection
- **WHEN** the labels or collection of the unit differ from the create
- **THEN** the server evaluates the gates at the start

#### Scenario: A gate with the same ID and version
- **WHEN** an administrator deletes a gate and saves another gate with the same ID after the create
- **THEN** the server evaluates the gates at the start

#### Scenario: No stored digest
- **WHEN** the stored update has no digest of the decision at the create
- **THEN** the server evaluates the gates at the start

### Requirement: The access limits hold at each start

When a client starts a Pulumi update that changes state, the server SHALL check the current access limits of `unit:write` on each attempt, also when no input of the gates changed.

#### Scenario: Access limit
- **WHEN** an access limit refuses `unit:write` for the person who starts the update
- **THEN** the server answers 403 and gives no lease, and the update stays not started

### Requirement: The store sees a gate that commits before the start

The store SHALL compare the evaluated gate configuration of the stack in the transaction of the start with the configuration that the check read, and SHALL refuse the start when they differ. The server SHALL evaluate the current inputs again after a concurrent edit, and SHALL refuse the start when the configuration changes on each of three attempts.

#### Scenario: Gate commits between check and start
- **WHEN** a gate commits after the check and before the transaction of the start
- **THEN** the update does not start in that transaction, and the server checks the gates again

#### Scenario: The gates change three times
- **WHEN** the configuration differs in each of three attempts of one start
- **THEN** the server answers 503 with `gate.unavailable`, and the update stays not started

### Requirement: Only the stable creator's definitive gate denial ends the update

When the gates definitively refuse the start of an update by the person who created it, and the stable ID of the caller's principal record matches the stored stable creator ID, the server SHALL end the update as canceled with the reason. The end SHALL write an audit entry with the ID of the update and the reason. Each refusal of a start SHALL write a denied audit entry. A refusal of another person, a refusal of a recycled subject with another stable ID, a refusal of an update with no stored stable creator ID, a refusal by an access limit, a refusal by the job model, a refusal of a job token and an evaluation failure SHALL leave the update as it is.

#### Scenario: Another person starts the update
- **WHEN** a gate refuses the start of an update by a person who did not create it
- **THEN** the server answers 403, the update stays not started, and its creator can start it

#### Scenario: A recycled subject starts the update
- **WHEN** a deleted creator's subject is used again by a new principal record, and the gates refuse that caller's start
- **THEN** the server answers 403, and the update stays not started

#### Scenario: A creator with no stable ID
- **WHEN** the gates refuse the start of an update whose creator principal has no record, or an update that stores no stable creator ID
- **THEN** the server answers 403, and the update stays not started

#### Scenario: A second start shows the reason and how to recreate
- **WHEN** a client starts an update that the server ended after a refusal
- **THEN** the server answers 409 with the reason, the decision record ID and the command that creates a new update

#### Scenario: The stack is not blocked
- **WHEN** the start of an update is refused, and the person removes the gate and runs `pulumi up`
- **THEN** the new update starts

#### Scenario: A job starts the update of a person
- **WHEN** a gate refuses the start of an update with the token of a job
- **THEN** the server answers 403, and the update stays not started

#### Scenario: The gates cannot record
- **WHEN** the store cannot take the decision record at the start
- **THEN** the server answers 503, and the update stays not started

### Requirement: An update waits at most 24 hours for its start

The server SHALL refuse the start of an update that is 24 hours old or older with `409` and the code `update.expired`. An authorized human attempt SHALL lazily finalize the expiry and end the update as canceled with the reason and an audit entry. The answer SHALL show the expiry time, the reason and how to run the command again to create a new update. A start with a job token or another machine credential SHALL leave the update as it is. No background job ends an update.

#### Scenario: A job starts an old update
- **WHEN** a job starts an update 24 hours after its create
- **THEN** the server answers 409 with `update.expired`, and the update stays not started

#### Scenario: Start after 24 hours
- **WHEN** a person starts an update 24 hours after its create
- **THEN** the server answers 409 with `update.expired` and the expiry time, reason and command, and the update has the status canceled

#### Scenario: A second start after expiry
- **WHEN** a client starts an update that the server ended after its expiry
- **THEN** the server answers 409 with the expiry time, the reason and how to recreate the update

#### Scenario: Start before 24 hours
- **WHEN** a client starts an update one second before the update is 24 hours old
- **THEN** the update starts
