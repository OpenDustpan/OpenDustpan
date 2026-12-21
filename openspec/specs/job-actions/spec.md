# job-actions Specification

## Purpose
A job action is a request that a principal makes to start, cancel, confirm or redact a job through the job service routes. This capability covers the routes that carry these actions and the refusals that they return. It does not cover how the server plans or runs the job.

## Requirements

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

### Requirement: Approve job

When a principal with the action `job:approve` approves a job that waits for approval, the server SHALL record the approval with actor, time and plan revision.

#### Scenario: Approve a waiting job
- **WHEN** a principal with the action `job:approve` approves a waiting job
- **THEN** the approval is recorded with an audit entry

#### Scenario: Approve without the action
- **WHEN** a principal without the action approves
- **THEN** the server answers 403 access.denied

### Requirement: Stale plan refusal

If the shown plan revision differs from the current plan revision, then the server SHALL refuse the approval.

#### Scenario: Approve after a new plan
- **WHEN** the shown revision is old
- **THEN** the server answers 409 job.wrong-state

### Requirement: Reject job

When a principal with the approve action rejects a job that waits for approval, the server SHALL record the rejection with actor and time.

#### Scenario: Reject a waiting job
- **WHEN** a principal with the approve action rejects
- **THEN** the rejection and an audit entry are recorded

### Requirement: Confirm job

When a principal with the start action of the job on its unit confirms a job that waits for confirmation, the server SHALL record the confirmation. The start action is `unit:run-plan`, `unit:run-apply`, `unit:run-destroy` or `unit:write-back`, as the kind of the job says. The server SHALL accept a verdict on a confirmation, `approve` or `reject`, only from the person who started the job. The job service and the HTTP handler SHALL each check this, and the server SHALL write one denied audit entry for each refusal.

#### Scenario: Confirm a step
- **WHEN** a principal with the start action of the job confirms a waiting job
- **THEN** the confirmation is recorded

#### Scenario: Confirm a job that does not wait
- **WHEN** a principal confirms such a job
- **THEN** the server answers 409 job.wrong-state

#### Scenario: Rejection by another person is refused
- **WHEN** a principal who holds the start action of the job, and who did not start the job, posts the verdict `reject` to its confirmation route
- **THEN** the server answers 403 access.denied, writes one denied audit entry and does not change the job

#### Scenario: A holder of job:cancel does not reject a confirmation of another person
- **WHEN** a principal who holds `job:cancel` and did not start the job posts the verdict `reject` to its confirmation route
- **THEN** the server answers 403 access.denied, and the principal can stop the job with the cancel route

#### Scenario: Rejection by the requester
- **WHEN** the person who started the job posts the verdict `reject` to its confirmation route
- **THEN** the server ends the job rejected, with no fresh step and no plan binding

### Requirement: Redact job log

When a principal with the action `unit:redact` posts a redact request, the server SHALL replace each literal match in the named log version with the marker.

#### Scenario: Redact a secret
- **WHEN** a principal with the action `unit:redact` redacts
- **THEN** each match is replaced and an audit entry is written

#### Scenario: Unknown version
- **WHEN** the log version has no row
- **THEN** the server answers 404 job.not-found

### Requirement: Redact validation

If a redact request carries an empty match, then the server SHALL refuse the request.

#### Scenario: Empty match
- **WHEN** a substitution has an empty match
- **THEN** the server answers 400 and keeps the log unchanged

### Requirement: Break-glass start

When a start carries the break-glass flag and a reason, the server SHALL apply the namespace break-freeze rule.

#### Scenario: Blocked by rule
- **WHEN** a freeze blocks the start
- **THEN** the server answers 403 job.frozen

### Requirement: Redact body limit

The server SHALL accept a redact request body that holds each field at its limit with each byte in its longest JSON form, and SHALL refuse a larger body with 413. A match SHALL be UTF-8 text.

#### Scenario: Largest valid request
- **WHEN** a redact request holds 100 substitutions of 4096 bytes each, each byte as a `\u00XX` escape
- **THEN** the server accepts the body and redacts the log

#### Scenario: Body over the limit
- **WHEN** a redact request body is one byte longer than the derived limit
- **THEN** the server answers 413 `request.body-too-large` with the limit and keeps the log unchanged

#### Scenario: Match that is not UTF-8
- **WHEN** a match holds a byte that is not valid UTF-8 or a lone surrogate escape
- **THEN** the server answers 400 `request.body-invalid` and keeps the log unchanged
