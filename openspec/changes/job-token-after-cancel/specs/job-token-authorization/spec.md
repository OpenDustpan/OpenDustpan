## ADDED Requirements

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

### Requirement: Lease of a Pulumi update that a job started

The lease of an update that a job started SHALL work only while the job is live and holds the stack. It SHALL end when the job ends or when the grace of its cancel passes. For an update that changes the stack, the phase SHALL also have passed the apply decision.

#### Scenario: Lease after the job
- **WHEN** a request uses the lease after the job ended or after the grace of its cancel
- **THEN** the server refuses the request with 403, keeps the state and the update, and writes an audit entry with the outcome denied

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
