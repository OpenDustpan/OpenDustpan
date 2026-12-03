# jobs Specification

## Purpose
The jobs capability covers the runner jobs of a unit: their phases, the plan that a job applies, and the check that refuses to apply a plan when the state of the unit changed after the plan. The server reads one stored state version of each unit for that check, and it writes that version in the same transaction as each state write of each tool.

## Requirements

### Requirement: A stale plan never applies
The server SHALL refuse the dispatch of an apply when the current state
version of the unit differs from the version that the plan read. The current
state version SHALL come from the state write of the unit's tool, recorded in
the same transaction as that write.

#### Scenario: State changes after approval (OpenTofu)
- **GIVEN** an approved plan of workspace `payments-prod` that read version A
- **WHEN** a `tofu apply` from another machine writes version B, and the job dispatches its apply
- **THEN** the dispatch fails with `ErrPlanStale`, the reconciler sends the job back to its plan phase (`replan`, as today), and the replan reason names versions A and B

#### Scenario: State changes in the middle of a Pulumi update
- **GIVEN** a plan that read a checkpoint of a running update
- **WHEN** the same update saves another checkpoint with other content
- **THEN** the dispatch fails with `ErrPlanStale`

#### Scenario: Restore after the plan
- **GIVEN** an approved plan that read version A
- **WHEN** a portable restore puts back another state of the unit
- **THEN** the dispatch fails with `ErrPlanStale`

#### Scenario: State unchanged
- **GIVEN** an approved plan that read version A
- **WHEN** no state write happens before the dispatch
- **THEN** the apply runs

### Requirement: A final state version closes write-back jobs and feeds triggers
A final state version SHALL close the awaiting write-back jobs of its unit and
SHALL be the version that `follows` triggers read, in the same transaction as
the state write.

#### Scenario: Lock and unlock without a write
- **GIVEN** workspace `vpc` with final version A
- **WHEN** a `tofu plan` locks and unlocks the state and writes nothing
- **THEN** the final version stays A and no `follows` plan starts

#### Scenario: Allowed unlocked write
- **GIVEN** a workspace that allows writes without a lock
- **WHEN** a write without a lock makes version B current
- **THEN** B is final, and a waiting write-back job of the workspace closes

#### Scenario: Follows trigger fires
- **GIVEN** unit `network` with a `follows` trigger on unit `vpc`
- **WHEN** an apply of `vpc` releases its state lock
- **THEN** a plan of `network` starts

### Requirement: A job token issue into a namespace with no row is not found

When a job token store issues a token with a fence whose namespace has no row, it SHALL return `namespace.ErrNotFound` and write nothing, in every implementation of the port.

#### Scenario: The namespace was deleted
- **WHEN** a caller issues a job token with the fence of a namespace that was deleted
- **THEN** the store returns namespace.ErrNotFound, not namespace.ErrFenced, and stores no token

### Requirement: A rejection by another person needs the cancel action
The server SHALL accept a verdict `reject` on an approval gate only from a principal that holds `job:approve` on the unit of the job, and, when the principal is not `Job.StartedBy`, also `job:cancel` on that unit. The server SHALL check the second action in the job service and in the HTTP handler. When the authorizer fails, the server SHALL deny. A denial SHALL write one audit entry that names `job:cancel` and the unit, and SHALL NOT change the job.

#### Scenario: Another person without the cancel action
- **GIVEN** a job that a person started, and a second person with `job:approve` and without `job:cancel` on its unit
- **WHEN** the second person rejects the job
- **THEN** the answer is 403 `access.denied` and names `job:cancel`
- **AND** the job keeps its state and one audit entry records the refusal

#### Scenario: Another person with both actions
- **GIVEN** a second person with `job:approve` and `job:cancel` on the unit
- **WHEN** the second person rejects the job
- **THEN** the job ends in the state `rejected` and the audit entry names `job:approve`

#### Scenario: The requester without the cancel action
- **GIVEN** a requester with `job:approve` and without `job:cancel`, as a custom grant gives
- **WHEN** the requester rejects its own job
- **THEN** the job ends in the state `rejected`

#### Scenario: The authorizer fails
- **WHEN** the authorizer returns an error for `job:cancel` during a rejection by another person
- **THEN** the answer is 403 `access.denied` and the job keeps its state

#### Scenario: An approval is not affected
- **WHEN** a person with `job:approve` and without `job:cancel` approves a job that another person started
- **THEN** the approval follows the rules of the approval gate and needs no `job:cancel`

#### Scenario: The call that the docs page shows works against a real server
- **GIVEN** a running server, a job that a person started, and a second person with `job:approve` and without `job:cancel` on its unit
- **WHEN** the e2e suite lists the grants of the unit and the second person rejects the job
- **THEN** the grant list shows `job:approve` and not `job:cancel` for the second person
- **AND** the rejection answers 403 `access.denied` and names `job:cancel`, as the docs page `docs/guides/approval-rules.md` shows
