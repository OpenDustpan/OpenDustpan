## MODIFIED Requirements

### Requirement: Cancel of a damaged job

When a developer cancels a job whose stored body the server cannot read, the server SHALL set the job state to failed, SHALL answer with a reason that says that it cannot tell if a change began, and SHALL leave the durable operation of the job unchanged. The audit entry SHALL name the person and the new state.

#### Scenario: Cancel of a damaged dispatched job
- **WHEN** a developer cancels a damaged job whose durable operation is pending
- **THEN** the job state reads failed, and the operation is still pending with no cancel request

#### Scenario: Second cancel of a damaged job
- **WHEN** a developer cancels a damaged job that a cancel already ended
- **THEN** the server answers 409 job.wrong-state, and the job state still reads failed
