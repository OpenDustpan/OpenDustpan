# apply-claim-needs-apply-phase Specification

## Purpose
An apply claim reserves resources for an apply. This capability says which jobs can register one.

## Requirements

### Requirement: Only a job that applies registers an apply claim

The system MUST refuse an apply claim of a job that has no apply phase. It MUST store no claim and write a denied audit entry that names the job and the reason.

#### Scenario: A job that only plans

- **WHEN** a job of the operation plan sends a claim with its job token
- **THEN** the server answers 403 with the reason, and the resources stay free for other jobs

#### Scenario: A job that applies

- **WHEN** a job with an apply phase sends a claim in its plan phase
- **THEN** the server accepts the claim

#### Scenario: The job cannot be read

- **WHEN** the server cannot read the job of the token
- **THEN** it stores no claim
