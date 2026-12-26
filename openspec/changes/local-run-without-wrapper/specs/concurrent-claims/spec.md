## MODIFIED Requirements

### Requirement: Reject bad workspace or base

When a caller registers a claim on a missing, deleted or locked workspace or with an unknown base state version, the server SHALL answer 404, 410 or 422 and store no claim. When a runner job registers a claim on a workspace whose lock has the reason local-without-wrapper, the server SHALL also end the job as blocked. For each other lock, for example the short lock of another runner job that publishes its state, or a manual lock, the server SHALL NOT change the job, so that the job can register again.

#### Scenario: Unknown workspace or base rejected
- **WHEN** a caller registers a claim on a missing, deleted or locked workspace or with an unknown base
- **THEN** the server answers 404, 410 or 422 and stores no claim

#### Scenario: Runner job meets a plain local run
- **WHEN** a runner job registers a claim while the workspace lock has the reason local-without-wrapper
- **THEN** the server answers 422 with the code claim-locked, stores no claim, and ends the job as blocked with a reason that names the holder and no blocking claim

#### Scenario: Runner job meets the publish lock of another job
- **WHEN** a runner job registers a disjoint claim while another runner job holds the workspace lock to publish its state
- **THEN** the server answers 422 with the code claim-locked, stores no claim and does not change the job, and the job can register again after the release

#### Scenario: Runner job meets a manual lock
- **WHEN** a runner job registers a claim while a person holds a manual lock on the workspace
- **THEN** the server answers 422 with the code claim-locked, stores no claim and does not change the job

#### Scenario: Claim with no job on a locked workspace
- **WHEN** the local wrapper registers a claim with no job on a locked workspace
- **THEN** the server answers 422 with the code claim-locked, stores no claim, and changes no job
