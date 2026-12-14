# access-token-claims Specification

## Purpose
Access limits use the ref, protected branch flag and start source recorded for a job. Calls without a job have no job claims.

## Requirements

### Requirement: Access facts hold the token claims

When the server checks the access limits of a call with a job token, the facts of the limit SHALL hold the ref, the protected flag and the source of the start of the job.

#### Scenario: Limit refuses an unprotected ref
- **WHEN** a limit forbids a state write unless the ref is protected, and a job from an unprotected ref writes state
- **THEN** the server refuses the write with the code gate.limited and the decision record names the limit

#### Scenario: Limit allows a protected ref
- **WHEN** the same limit holds and a job from a protected ref writes state
- **THEN** the limit does not refuse the write

### Requirement: Zero value without a job

When the subject of a call has no job, the facts SHALL hold an empty ref, the flag false and an empty source.

#### Scenario: Subject with no job fails closed
- **WHEN** a limit forbids a write unless the ref is protected, and a person writes state with a session
- **THEN** the server refuses the write

#### Scenario: Claim of another credential is ignored
- **WHEN** a subject holds a job claim and a credential that is not a job token
- **THEN** the facts hold the zero value

### Requirement: Schema minor for each subject

The engine SHALL know the access schema at version 1.1 and each decision point schema at version 1.0, and SHALL refuse any other version.

#### Scenario: Access schema 1.0 is refused
- **WHEN** a request names the access schema at version 1.0
- **THEN** the engine refuses it with an invalid-schema error

#### Scenario: Decision point schema 1.1 is refused
- **WHEN** a request names a decision point schema at version 1.1
- **THEN** the engine refuses it with an invalid-schema error

#### Scenario: Wrong type is refused
- **WHEN** a request holds a text in the field refProtected
- **THEN** the engine refuses the request
