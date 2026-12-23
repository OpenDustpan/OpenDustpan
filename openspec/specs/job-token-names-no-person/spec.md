# job-token-names-no-person Specification

## Purpose
Say what an answer to a job token names in place of a person who holds a lock, made a state or registered a claim.

## Requirements

### Requirement: No name of a person for a job token

The system MUST NOT name a person in an answer to a job token on the routes of the Pulumi CLI, of OpenTofu and of the claims of a workspace. It MUST name the job that holds the object, or `another-principal` when no job is known.

#### Scenario: A person holds the lock

- **WHEN** a person holds the lock of a workspace and a job token asks for the lock
- **THEN** the refusal says that the workspace is locked and does not hold the login of the person

#### Scenario: Another job holds the lock

- **WHEN** another job holds the lock of a workspace and a job token asks for the lock
- **THEN** the refusal names that job and not the person who started it

#### Scenario: A manual lock

- **WHEN** a manual lock of a person refuses a run of a job
- **THEN** the refusal has the time and the reason of the lock and does not hold the login of the person

#### Scenario: A person reads the same object

- **WHEN** a person with the right to read the unit reads the same lock
- **THEN** the answer names the holder
