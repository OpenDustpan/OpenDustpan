# job-token-start-reads Specification

## Purpose
A tool that runs in a job reads its organization before it touches its unit. This
spec says which start-up reads a job token can make, and what a person can see of
them.

## Requirements

### Requirement: Start-up read of a job token

The system MUST answer the entitlement set of the organization of the job to a job token of a live job, when a stored grant of the person who started the job opens that namespace. It MUST refuse each other organization.

#### Scenario: OpenTofu starts in a job

- **WHEN** OpenTofu with a `cloud` block runs `init` and `plan` with the job token of a plan phase
- **THEN** both commands succeed

#### Scenario: The answer names its reasons

- **WHEN** a job token reads the entitlement set of the organization of its job
- **THEN** the answer names the grant of the person who started the job and the item of the token limit

#### Scenario: A client address outside the IP allowlist

- **WHEN** a job token reads the entitlement set from an address outside the IP allowlist of the namespace
- **THEN** the system answers 403 for the address and writes a denied audit entry

#### Scenario: Another organization

- **WHEN** a job token reads the entitlement set of another organization
- **THEN** the system answers the 404 of an unknown organization and writes a denied audit entry

#### Scenario: Lost grants

- **WHEN** the person who started the job has no grant in the namespace any more
- **THEN** the system answers the 404 of an unknown organization and writes a denied audit entry

#### Scenario: Another discovery route

- **WHEN** a job token lists the workspaces of its organization
- **THEN** the system answers 404 and writes a denied audit entry

### Requirement: Limit of a job token in the API

The API of a job MUST show the actions and the start-up read that its token can use in the current phase.

#### Scenario: Read the limit

- **WHEN** a person who can read a job reads it while its token can work
- **THEN** the answer lists the actions and the start-up read of its token

#### Scenario: A job with no live token

- **WHEN** a person reads a job that waits for an approval, or a job that ended
- **THEN** the answer has no token limit
