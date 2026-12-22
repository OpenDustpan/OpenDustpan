## MODIFIED Requirements

### Requirement: Cancel job

When a principal with the action `job:cancel` cancels a job that has not reached a final state, the server SHALL accept the cancel and write an audit entry. A job that runs SHALL move to canceling, and its executor ends it. Any other job SHALL move to canceled. A second cancel of a canceling job SHALL change nothing and write no second entry.

If the job ended, or its change is in git for good after a direct push or a merged review request, then the server SHALL refuse the cancel with 409 job.wrong-state. The capability `job-cancel` gives the end of the job and of its durable operation for each state.

#### Scenario: Cancel a queued job
- **WHEN** a principal with the action `job:cancel` cancels a queued job
- **THEN** the job is canceled and an audit entry is written

#### Scenario: Cancel a running job
- **WHEN** a principal with the action `job:cancel` cancels a running job
- **THEN** the job is canceling and an audit entry is written

#### Scenario: Cancel a finished job
- **WHEN** a principal cancels a finished job
- **THEN** the server answers 409 job.wrong-state

#### Scenario: Cancel a job with a settled delivery
- **WHEN** a principal cancels a job whose change is in git for good
- **THEN** the server answers 409 job.wrong-state
