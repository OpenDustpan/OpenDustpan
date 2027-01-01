## ADDED Requirements

### Requirement: A Pulumi import and a Pulumi restore fill the state facts

With the gates on, the server SHALL read the current state and the new state of a Pulumi stack import and of a Pulumi restore, within its bounds, and give the gates `state.available`, `state.resources` and `state.removed`. It SHALL write only over the state that the gates read. A read that fails SHALL refuse the write with a denied audit entry. A server whose memory budget is full now SHALL answer 503 and write no entry, because the client can send the same write again.

#### Scenario: An import that removes a guarded resource
- **WHEN** a gate denies `context.state.available && context.state.removed.contains("<URN>")` and a client imports a state without that resource
- **THEN** the server refuses the import with 403 and the state does not change

#### Scenario: An import that keeps the resource
- **WHEN** the client imports a state that keeps the resource
- **THEN** the import goes on

#### Scenario: A restore that removes a guarded resource
- **WHEN** such a gate holds for the operation `rollback` and a client restores a version without that resource
- **THEN** the server refuses the restore with 403 and the state does not change

#### Scenario: A resource that waits for its delete
- **WHEN** the new state holds only a resource that waits for its delete for a URN of which the current state holds a live one
- **THEN** `state.removed` holds that URN

#### Scenario: A state over a bound
- **WHEN** the new state or the current state nests deeper than 100, or holds more than 100000 resources
- **THEN** the server refuses the write with the code `gate.limit`

#### Scenario: A state whose resources are ambiguous
- **WHEN** a state holds the member `resources` two times
- **THEN** the server refuses the write with the code `gate.unavailable`, and no gate sees a fact

#### Scenario: A body that does not arrive in time
- **WHEN** the body of an import does not arrive in 30 seconds
- **THEN** the server answers 408 with the code `state.read-timeout` and writes a denied audit entry

#### Scenario: Another update saved a state
- **WHEN** another update saves a state after the gates read the current one
- **THEN** the store refuses the write with 409 and keeps the other state

#### Scenario: The gates are off
- **WHEN** the server runs with the gates off
- **THEN** an import and a restore read no state for the gates
