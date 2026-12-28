## ADDED Requirements

### Requirement: An apply job starts and waits for the approval default

The server SHALL accept the operations `apply` and `destroy` for an OpenTofu workspace on a runner. When an approval default covers the workspace, the job SHALL wait in `awaiting-approval` after its plan phase, and the server SHALL dispatch the apply phase only after the approvals that the default requires.

#### Scenario: Apply waits then continues
- **WHEN** a person starts an apply job on a workspace that an approval default of two approvers covers, and the plan phase ends
- **THEN** the job is in `awaiting-approval`, and after two distinct approvers send a verdict with the binding of the stored plan the job is queued and the server dispatches the apply phase

#### Scenario: Apply with no default needs no approval
- **WHEN** a person starts an apply job on a workspace that no approval default covers
- **THEN** the job waits for no approval and the apply phase dispatches after the plan phase

#### Scenario: Another tool keeps its refusal
- **WHEN** a person starts an apply job on a stack of the Pulumi CLI
- **THEN** the server answers 422 with the code `job.unsupported` and stores no job

### Requirement: A missing part of the server refuses a job that changes resources

While the server cannot give the code of a job to a runner, or cannot check the claim on the resources when a runner takes the apply phase, it SHALL refuse the start and each claim of a job that can change resources. Each missing part SHALL have its own code. The refusal SHALL name each missing part and write a denied audit entry.

#### Scenario: The start names the missing parts
- **WHEN** a person who may apply starts an apply or a destroy of an OpenTofu workspace, and both parts are missing
- **THEN** the server answers 422 with the code `job.no-source` and a message that names both parts, stores no job, and writes a denied audit entry

#### Scenario: A stored job does not reach a runner
- **WHEN** a runner claims a phase of an apply job that is in the database, and a part is missing
- **THEN** the runner gets no phase, and the job fails with a reason that names the part

### Requirement: The dispatch rechecks the approval defaults and only adds

Before the server dispatches a queued job, it SHALL read the approval defaults of the unit again. A default that adds a requirement SHALL put the job back in `awaiting-approval` with a reason that names the default. A default that was removed or lowered SHALL NOT release a job that waits.

#### Scenario: A default saved after the start blocks the dispatch
- **WHEN** an administrator saves an approval default after a job started without a gate, and the job is queued to dispatch its apply phase
- **THEN** the job goes to `awaiting-approval` and the apply phase does not dispatch

#### Scenario: A removed default does not release the wait
- **WHEN** an administrator removes the approval default while a job waits in `awaiting-approval`
- **THEN** the job stays in `awaiting-approval` until the stored gate has its approvals

#### Scenario: The recheck fails closed
- **WHEN** the server cannot read the approval defaults at the dispatch
- **THEN** the job is not dispatched, it stays `queued` with the wait reason `approval-defaults`, and the audit log holds a denied entry of the check

### Requirement: The claim of a phase that changes meets the freeze and the lock again

When a runner claims a phase that changes resources, the server SHALL check the change freeze and the manual lock of the unit again, in the transaction of the claim. While one of them stops the phase, the runner SHALL get no phase, and the job SHALL go back to `queued` with the wait reason `frozen` or `locked` and an audit entry of the refused claim.

#### Scenario: A freeze starts after the dispatch
- **WHEN** a freeze starts after the dispatch of an apply phase and before a runner claims it
- **THEN** the runner gets no phase, the job is `queued` with the wait reason `frozen`, and the phase dispatches again after the freeze ends

#### Scenario: A break-glass that the start recorded stays valid
- **WHEN** a runner claims the phase of a job whose break-glass names the active freeze
- **THEN** the runner gets the phase

#### Scenario: A plan phase does not wait
- **WHEN** a freeze or a manual lock starts after the dispatch of a plan phase
- **THEN** a runner can claim the plan phase

#### Scenario: A deliver phase whose commit began goes on
- **WHEN** the executor of a deliver phase stops after its commit began, and a freeze starts
- **THEN** the next executor gets the phase and can look for the commit

#### Scenario: The unit left the inventory after the dispatch
- **WHEN** a runner claims a phase that changes, and its unit is no longer in the inventory
- **THEN** the runner gets no phase, and the job is `failed` with a reason

### Requirement: A phase that changes dispatches again only after a claim that the job knows

The server SHALL NOT dispatch again a phase whose earlier claim began a change. It SHALL NOT dispatch a phase that changes resources when the operation of the phase had a claim that the job does not know.

#### Scenario: A restore brings back a job that is older than its operation
- **WHEN** a restore brings back a waiting job, and a later claim of its apply phase already ran
- **THEN** the server does not dispatch the phase again

### Requirement: The audit entry of a start names the policy version

When the policy of a start decides, the audit entry of the start SHALL name the policy version of the decision.

#### Scenario: The entry names the policy
- **WHEN** a job starts under the approval defaults
- **THEN** the audit entry of the start holds the policy version `approval-defaults`
