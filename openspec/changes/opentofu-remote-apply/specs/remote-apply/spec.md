## ADDED Requirements

### Requirement: The apply runs on a runner

When a person runs `tofu apply` on a workspace with `execution-mode` `agent`, the server SHALL run the plan and the apply as two phases of one job on a runner.

#### Scenario: Apply after a confirmation
- **WHEN** the person answers `yes` to the plan and no approval is needed
- **THEN** the CLI shows the log of the apply and the job token writes the new state version

#### Scenario: Apply not confirmed
- **WHEN** the person answers `no`
- **THEN** the run is `discarded` and no state version is written

#### Scenario: Plan with no change
- **WHEN** the plan phase finds no change
- **THEN** the run is `planned_and_finished` and no apply phase runs

### Requirement: A request to apply is not an approval

The server SHALL record `actions/apply` as a request to apply, and SHALL NOT count it as an approval.

#### Scenario: The terminal waits for another person
- **WHEN** a rule needs the approval of another person and the starter answers `yes`
- **THEN** the run is `confirmed` until the other person approves, and then the CLI shows the apply

#### Scenario: Another person sends the request
- **WHEN** a principal with `unit:run-apply` that did not start the run sends `actions/apply`
- **THEN** the server accepts it and the audit entry names that principal

#### Scenario: Request with no permission
- **WHEN** a principal without `unit:run-apply` sends `actions/apply`
- **THEN** the server answers 403, stores no request and writes a denied audit entry

#### Scenario: Approval rejected
- **WHEN** an approver rejects the job, or nobody approves before the end of the wait
- **THEN** the run is `discarded`, and a CLI that waits shows the reason and ends with exit code 1

#### Scenario: Abandoned run
- **WHEN** nobody sends a request to apply before the end of the wait
- **THEN** the server ends the job `expired`, and the workspace takes a new run

#### Scenario: Run confirmable after the plan
- **WHEN** the CLI reads the run directly after the end of the plan log
- **THEN** `is-confirmable` is true

#### Scenario: Requester lost the action
- **WHEN** the requester loses `unit:run-apply` before the last approval
- **THEN** the run is `errored`, nothing is applied and a denied audit entry is written

### Requirement: No gate is skipped

While the server does not evaluate an enforced gate of `change.planned` or `change.apply` for a job, it SHALL refuse the start and the claim of a job with an apply phase that the gate covers.

#### Scenario: Enforced gate at change.apply
- **WHEN** an enforced gate at `change.apply` covers the workspace and the person runs `tofu apply`
- **THEN** the server answers 409 with the code `job.gate-enforced` and the name of the gate, and starts no job

### Requirement: Secrets stay out of the apply log

The server SHALL mask the run variables in the log of the apply phase.

#### Scenario: Provisioner prints a variable
- **WHEN** a step of the apply prints the value of a secret `-var`
- **THEN** the log holds only the mask

### Requirement: A stale plan ends the run

When the state changed after the plan, the server SHALL end the run of a CLI as `errored` and SHALL NOT plan again.

#### Scenario: State write between the plan and the confirmation
- **WHEN** a workstation writes the state after the plan and the person then answers `yes`
- **THEN** the run is `errored` and the terminal shows "The state changed after the plan. Run tofu apply again."

#### Scenario: Plan too old at the dispatch
- **WHEN** the plan is older than the maximum plan age and the state did not change
- **THEN** the terminal shows that the plan is too old, and does not say that the state changed

#### Scenario: Job that no CLI started
- **WHEN** the plan of a job with another source kind is stale
- **THEN** the job goes back to its plan phase

### Requirement: Automatic apply obeys the approval rules

The server SHALL apply a run with `auto-apply` and no second request only when the decision record of `change.planned` has `autoApply: true` and no approval requirement waits.

#### Scenario: No requirement
- **WHEN** the record has `autoApply: true` and no requirement waits
- **THEN** `tofu apply -auto-approve` applies with no prompt

#### Scenario: Requirement waits
- **WHEN** an approval requirement waits
- **THEN** the run is `confirmed` and applies after the last approval with no other call

#### Scenario: No decision record
- **WHEN** the job has no decision record of `change.planned`
- **THEN** the server does not apply the run on its own

### Requirement: Saved cloud plan

The server SHALL keep the plan of `tofu plan -out FILE` until a request to apply or until the maximum plan age.

#### Scenario: Apply a saved plan
- **WHEN** the person runs `tofu apply FILE` before the maximum plan age
- **THEN** the job applies the stored plan of that run

#### Scenario: Saved plan too old
- **WHEN** the plan is older than the maximum plan age
- **THEN** `is-confirmable` is false and `actions/apply` answers 409

#### Scenario: Saved plan with -auto-approve
- **WHEN** the person runs `tofu apply -auto-approve FILE`
- **THEN** the CLI shows a text that says to omit `-auto-approve` and ends with exit code 1, and the run still waits

### Requirement: Remote backend

The server SHALL serve the plan and the apply for the `remote` backend.

#### Scenario: Apply through the remote backend
- **WHEN** a configuration with the `remote` backend runs `tofu apply`
- **THEN** the job runs on a runner as for the `cloud` block

### Requirement: Cancel and discard

The server SHALL cancel the job for `actions/cancel` and SHALL reject a waiting job for `actions/discard`.

#### Scenario: Cancel during the apply
- **WHEN** the person confirms the cancel during the apply phase
- **THEN** the step gets `SIGINT`, the grace period of the runner pool holds, and the state lock is free at the end

#### Scenario: Discard names the principal
- **WHEN** a principal discards a run that waits
- **THEN** the job is `rejected` and its reason names the principal

### Requirement: Arguments of a run

The server SHALL accept only addresses that match the grammar of a resource address, and SHALL give each one to the tool as one argument.

#### Scenario: Hostile address
- **WHEN** `target-addrs` holds a quote outside an instance key, a newline, a `;` or a flag
- **THEN** the server answers 422 and starts no job

#### Scenario: Address with an instance key
- **WHEN** `target-addrs` holds `aws_instance.a["key"]`
- **THEN** the server gives this address to the tool

#### Scenario: Unknown job state
- **WHEN** the adapter reads a job state that it does not know
- **THEN** the run is `errored` and never `applied`
