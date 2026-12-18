## ADDED Requirements

### Requirement: give-back-audit

When a claim gives a phase back after a read error of the job, of the namespace fence or of the gates, the server SHALL write one denied audit entry for each job, cause and window, through the shared denial limiter. The entry SHALL carry the count of the give-backs that it stands for, and no give-back SHALL leave the count.

#### Scenario: One give-back
- **WHEN** a claim gives a phase back after a read error
- **THEN** the server writes one entry with the outcome denied, the code of the cause and the count 1

#### Scenario: A burst of polls
- **WHEN** polls give the same job back many times in one window
- **THEN** the server writes one entry in the window, and the next entry of the job and the cause carries the count of the others

#### Scenario: A failed append
- **WHEN** the append of the entry fails
- **THEN** the claim is still given back, and the next entry carries the count of the failed one
