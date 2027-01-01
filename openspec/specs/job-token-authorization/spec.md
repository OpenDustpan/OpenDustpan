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

### Requirement: Job token during a cancel

When a user cancels a running job, the server SHALL refuse new steps and new credentials for the job at once. The job token SHALL still write state under the lock that the job took itself, when its phase passed the apply decision, and SHALL still release this lock. The server SHALL refuse each other request with the job token and write an audit entry with the outcome denied. The job token SHALL end when the job ends or when the grace of the cancel passes. An error of the contact with a controller SHALL NOT end the job token.

#### Scenario: New credentials after a cancel
- **WHEN** a canceling job asks for a new step, a new job token or a new proxy session
- **THEN** the server refuses the request at once

#### Scenario: Last state write of a canceled apply
- **WHEN** a canceling job that passed the apply decision writes state under its own lock, or releases this lock, before the job ends and before the grace passes
- **THEN** the server accepts the request

#### Scenario: Other requests of a canceled job
- **WHEN** a canceling job sends a read, a read that a tool makes at its start, a new lock or a request for another unit
- **THEN** the server refuses the request and writes an audit entry with the outcome denied

#### Scenario: Canceled plan
- **WHEN** a canceling job that did not pass the apply decision writes state under its lock
- **THEN** the server refuses the write with 403 and writes an audit entry with the outcome denied, and it still accepts the release of the lock

#### Scenario: Request after the grace
- **WHEN** a canceling job sends a request after the grace
- **THEN** the server refuses the request and keeps the current state

### Requirement: Lock of the job

A job SHALL write state only under the lock that it took itself with its job token.

#### Scenario: Lock of the person who started the job
- **WHEN** a job writes state while the person who started it, or another job of this person, holds the lock
- **THEN** the server refuses the write and keeps the current state

### Requirement: Encryption for the last write

While a step of its apply phase runs and the grace did not pass, the job token of a canceling job SHALL still encrypt values for the stack of the job. It SHALL NOT decrypt a value.

#### Scenario: Encryption of a canceled apply
- **WHEN** a canceling job asks to encrypt a value for its own stack while a step of its apply phase runs
- **THEN** the server encrypts the value

#### Scenario: Other encryption of a canceled job
- **WHEN** a canceling job asks to encrypt a value for another stack, in a plan phase, or while no step of its apply phase runs
- **THEN** the server refuses the request with 403 and writes an audit entry with the outcome denied

#### Scenario: Encryption after the end
- **WHEN** a job that ended, or whose grace passed, asks to encrypt a value
- **THEN** the server refuses the request

### Requirement: A job cancels only its own update

The server SHALL refuse the cancel of a Pulumi update with a job token, in each phase, unless the job of that token started the update. The refusal SHALL answer 403 and write a denied audit entry with the job ID. The stack service SHALL make this check without help from the adapter. A job that is itself being canceled SHALL NOT cancel an update.

#### Scenario: The update of the job
- **WHEN** a running job in its apply phase with permission to write cancels its own update
- **THEN** the server ends the update

#### Scenario: The update of a person
- **WHEN** a job in its apply phase cancels an update that a person or another job started
- **THEN** the server answers 403, the update stays running, and one denied audit entry names the job

#### Scenario: The update of a canceling job
- **WHEN** a user cancels a job while its update runs, and the job token then cancels that update
- **THEN** the server answers 403, the update stays running, and a person can cancel it

### Requirement: No job forces the release of a lock

The workspace service SHALL refuse a force-unlock that names a job, in each phase, without help from the rule of job tokens.

#### Scenario: Apply phase
- **WHEN** a request that names a job in its apply phase reaches the workspace service with a force-unlock
- **THEN** the service refuses it and the lock stays
