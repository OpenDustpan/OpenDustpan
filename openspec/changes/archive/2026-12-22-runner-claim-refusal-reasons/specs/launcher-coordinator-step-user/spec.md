## MODIFIED Requirements

### Requirement: Bound on refusals

The release of a job phase with `step-user-refused`, `launcher-exit`, `operation-pod-refused`, `image-pull-failed`, `sandbox-start-failed` or `work-refused` SHALL add 1 to `job.Phase.Refusals` in the transaction of the release. When no cancel of the job is requested, the third refusal SHALL fail the phase in the same transaction with a reason that starts with `the runner refused this phase 3 times.` and names the reason of the last release, and the audit entry SHALL have release `phase-failed` (rev2, lead, 2026-12-06).

#### Scenario: third refusal
- **WHEN** a runner releases the same phase with `step-user-refused` 3 times
- **THEN** the phase fails with the reason `the runner refused this phase 3 times. The last reason is step-user-refused.`, and no claim of the phase follows

#### Scenario: third refusal during a cancel
- **WHEN** a runner releases the same phase with `step-user-refused` for the third time after a cancel of the job was requested
- **THEN** the job ends canceled, and its reason does not start with `the runner refused this phase 3 times.`

#### Scenario: second refusal
- **WHEN** a runner releases the same phase with `step-user-refused` 2 times
- **THEN** the phase is in the queue again with `Refusals` 2

#### Scenario: an image that no runner can get
- **WHEN** runners release the same phase with `image-pull-failed` 3 times
- **THEN** the phase fails with the reason `the runner refused this phase 3 times. The last reason is image-pull-failed.`

#### Scenario: a runner that stops
- **WHEN** runners release the same phase with `runner-stopping` 4 times
- **THEN** the phase waits for the next claim, and its count of refusals is 0
