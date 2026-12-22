## MODIFIED Requirements

### Requirement: Reject bad workspace or base

When a caller registers a claim on a missing, deleted or locked workspace or with an unknown base state version, the server SHALL answer 404, 410 or 422 and store no claim. When a runner job registers a claim on a locked workspace, the server SHALL also end the job as blocked. This rule applies to each holder of the workspace lock, because the server cannot tell a plain local run from another holder.

#### Scenario: Unknown workspace or base rejected
- **WHEN** a caller registers a claim on a missing, deleted or locked workspace or with an unknown base
- **THEN** the server answers 404, 410 or 422 and stores no claim

#### Scenario: Runner job on a locked workspace
- **WHEN** a runner job registers a claim while another principal holds the workspace lock
- **THEN** the server answers 422 with the code claim-locked, stores no claim, and ends the job as blocked with a reason that names the holder and no blocking claim

#### Scenario: Claim with no job on a locked workspace
- **WHEN** the local wrapper registers a claim with no job on a locked workspace
- **THEN** the server answers 422 with the code claim-locked, stores no claim, and changes no job
