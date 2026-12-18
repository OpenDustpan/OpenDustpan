## MODIFIED Requirements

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
