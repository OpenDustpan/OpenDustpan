# job-token-authorization Specification

## Purpose
A job token is a credential that the server gives to the runner of one job. This capability covers what a job token may do: it acts only on the unit of its job, and the output read that an output-sharing rule allows. It does not cover how the token is issued or how a runner stores it.

## Requirements

### Requirement: A job token acts on its own unit

The server SHALL allow a job token to act only on the unit of its job, by the stable unit ID of the job, except the output read that an output-sharing rule allows.

#### Scenario: Another unit
- **WHEN** a job token asks for an action on a unit that is not the unit of its job
- **THEN** the server refuses with identity.ErrDenied and writes an audit entry

#### Scenario: No elevation
- **WHEN** a job token principal carries an administrator mark
- **THEN** the rule clears the mark and the token gets no more than its unit

### Requirement: An inconsistent job token is refused

The server SHALL refuse every action of a principal that carries a job ID and is not a consistent job token.

#### Scenario: Job ID without a job token
- **WHEN** a principal with a job ID but no job token credential asks for any action
- **THEN** the server refuses with identity.ErrDenied

### Requirement: A job token reaches its unit by the name of the route

The server SHALL resolve the stable unit ID of a unit that a route names, before it compares it with the unit of the job token, so that a job token acts on the route of its own unit and on no other unit.

#### Scenario: Own unit by name
- **WHEN** a step uses its job token on the state route of the unit of its job, which the route names by name
- **THEN** the server allows the action of the starter principal on that unit

#### Scenario: Another unit by name
- **WHEN** a step uses its job token on the state route of another unit
- **THEN** the server answers 403 and changes nothing

#### Scenario: Unit that does not exist
- **WHEN** a step uses its job token on a route that names no unit
- **THEN** the server refuses the action and reads or changes nothing

#### Scenario: Port fails
- **WHEN** the read of the stable unit ID fails
- **THEN** the server refuses the action with an error that is not a denial

### Requirement: A job cancels only its own update

The server SHALL refuse the cancel of a Pulumi update with a job token, in each phase, unless the job of that token started the update. The refusal SHALL answer 403 and write a denied audit entry with the job ID. The stack service SHALL make this check without help from the adapter. An import or a restore names no job, so only a person cancels one that did not end.

#### Scenario: The update of the job
- **WHEN** a job in its apply phase cancels an update that the job started
- **THEN** the server ends the update

#### Scenario: The update of a person
- **WHEN** a job in its apply phase cancels an update that a person or another job started
- **THEN** the server answers 403, the update stays running, and one denied audit entry names the job

### Requirement: No job forces the release of a lock

The workspace service SHALL refuse a force-unlock that names a job, in each phase, without help from the rule of job tokens.

#### Scenario: Apply phase
- **WHEN** a request that names a job in its apply phase reaches the workspace service with a force-unlock
- **THEN** the service refuses it and the lock stays
