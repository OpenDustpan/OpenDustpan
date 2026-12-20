## ADDED Requirements

### Requirement: An unlocked write of the HTTP backend fills the state facts

With the gates on, the server SHALL read the body of a state version with no lock on the HTTP backend, within its bounds, and give the gates `state.available`, `state.resources` and `state.removed` from the current state and the body. It SHALL write only if the current version is still the one that the gates read. A read that fails SHALL refuse the write.

#### Scenario: A push that removes a guarded resource
- **WHEN** a gate denies `context.state.available && context.state.removed.contains("terraform_data.gone")` and a client pushes with no lock a state without that resource
- **THEN** the server refuses the write with 403 and the state does not change

#### Scenario: A push that keeps the resource
- **WHEN** the client pushes with no lock a state that keeps the resource
- **THEN** the write goes on

#### Scenario: A state over a bound
- **WHEN** the body is above the bound of one state version, or the state nests deeper than 100, or holds more than 100000 instances
- **THEN** the server refuses the write with the code `gate.limit` and writes nothing

#### Scenario: Another version became current
- **WHEN** another version becomes current after the gates read the state
- **THEN** the store refuses the write and keeps no pending version
