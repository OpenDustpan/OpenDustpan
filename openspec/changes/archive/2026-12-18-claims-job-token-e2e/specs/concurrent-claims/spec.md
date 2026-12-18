## MODIFIED Requirements

### Requirement: Release and expiry of claim

When the job of an accepted claim ends or its lease expires, the server SHALL mark the claim ended with an end time.

#### Scenario: Job end releases
- **WHEN** the job of an accepted claim ends or fails
- **THEN** the server marks the claim ended with an end time

#### Scenario: Crash expires
- **WHEN** its runner crashes or its lease expires
- **THEN** the server marks the claim ended with an end time

#### Scenario: Job token claims end with their jobs
- **WHEN** two runner jobs on one workspace each register a disjoint claim with the job token of their phase, and then each job ends
- **THEN** the server accepts both claims, and marks each claim ended with an end time when its own job ends, while the claim of the other job stays accepted
