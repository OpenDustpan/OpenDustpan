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

### Requirement: The claim of an apply phase claims the whole workspace

The claim of an apply phase of an OpenTofu workspace SHALL store an accepted claim of the whole workspace for the job in the same transaction. The server SHALL take the plan and the base from the stored job and never from the runner. A refused claim SHALL change nothing else and SHALL give the runner no phase. A takeover SHALL keep the live claim of the same plan. Applies on one workspace run one after the other, also against a claim with other addresses.

#### Scenario: Another holder has the workspace

- **WHEN** a runner claims the apply phase while the local wrapper or another job holds a live claim on any address, or a tool holds the lock of the workspace
- **THEN** the job is `blocked`, the reason and the audit entry name the holder, and the runner gets no phase

#### Scenario: The state changed after the plan

- **WHEN** the current state version is not the version that the plan read
- **THEN** the job goes back to `queued` and plans again, and no claim is stored

#### Scenario: The workspace has no state

- **WHEN** the plan found no state and the workspace still has none
- **THEN** the claim records that there was no state, and names no state version

#### Scenario: A first state version comes before the claim

- **WHEN** the plan found no state and a state version commits before the claim
- **THEN** the job goes back to `queued` and plans again

#### Scenario: The lease of a wrapper claim ended

- **WHEN** the only other claim is a claim of the local wrapper whose lease ended
- **THEN** the server ends that claim with its audit entry and stores the claim of the job

#### Scenario: A waiting job holds no claim

- **WHEN** a freeze or a manual lock sends the job back to `queued` at a takeover
- **THEN** the claim of the job ends in the same transaction, and the next claim of the phase stores a new one

#### Scenario: The workspace was deleted under the claim

- **WHEN** a person deletes the workspace while the job holds its claim
- **THEN** the job ends as usual, and the audit entry of the end of the claim names the workspace as it was before the delete

### Requirement: The job of the whole-workspace claim stores its state

The server SHALL store each state that the job uploads under its live claim of the whole workspace with the exact bytes of the job, whatever the apply changed. It SHALL refuse a state with another lineage or with a serial that is not higher than the current one. It SHALL refuse a state when the current version is neither the base of the claim nor a version of the same attempt of the job.

#### Scenario: The apply changes more than managed resources

- **WHEN** the job uploads a state with other outputs, another data source, a deleted resource or another provider
- **THEN** the server stores the document unchanged as the current version

#### Scenario: The client encrypted the state

- **WHEN** the job uploads a state that the client encrypted
- **THEN** the server stores the document unchanged as the current version

#### Scenario: The first apply of a workspace

- **WHEN** the claim records that there was no state, and the job uploads two states one after the other
- **THEN** the server stores both, and the audit entry of each names no base

#### Scenario: The job skips serials

- **WHEN** the current state has serial 40 and the same attempt uploads serial 43 under its exclusive claim
- **THEN** the server stores serial 43 and the exact submitted bytes, also for encrypted state

#### Scenario: The claim ends during an HTTP write

- **WHEN** the claim ends while the request body streams but the HTTP lock remains
- **THEN** the server returns 409 and stores no version

#### Scenario: The runner lost the durable claim before the first snapshot

- **WHEN** a job declared a state and its durable claim expired or another runner took the phase before the upload committed
- **THEN** the commit transaction refuses the old attempt, even if the workspace lock and the whole-workspace claim still exist

#### Scenario: Another attempt made the current version

- **WHEN** the current version comes from an earlier attempt of the job
- **THEN** the server refuses the upload and changes nothing

#### Scenario: The claim ended before the upload

- **WHEN** the claim ended, and the job uploads its state after that
- **THEN** the server refuses the upload and changes nothing

### Requirement: The claim reads the stored state when it does not know whether the client encrypted it

When the server does not know whether the client encrypted the current state of the
workspace, the server SHALL read the stored state and SHALL record the answer for that
state version before it decides the claim again. A failed read SHALL record nothing. A
state that the server finds client-encrypted is stored under the rule of the
whole-workspace claim: with the exact bytes and serial of the job.

#### Scenario: The server does not know whether the client encrypted the state

- **WHEN** a runner takes the apply phase of a job after a restore of a portable backup
- **THEN** the server reads the stored state, records whether the client encrypted it, and decides the claim again

#### Scenario: The stored state cannot give the answer

- **WHEN** a runner takes the apply phase of a job after a restore, and the stored state is lost, damaged or sealed with another key
- **THEN** the job fails before a provider call, and its reason names the unknown record and the step that helps

### Requirement: A claim waits while the stored state cannot be read

When the read of the stored state before a claim fails for another cause than the content of the state, the phase SHALL wait and the server SHALL try again. The server SHALL make at most 6 tries for each dispatch, with pauses of 30 seconds, then 1, 2, 4 and 8 minutes. The reason of the job SHALL say why it waits.

#### Scenario: The storage does not answer

- **WHEN** a runner takes the apply phase of a job after a restore, and the read of the stored state meets an error of the storage, the key service or the database
- **THEN** the job stays dispatched, its reason names the failed read, the number of the try and the pause, and the record stays unknown
- **AND** no runner takes the phase before the pause ends, and the other jobs of the pool run

#### Scenario: The storage answers again

- **WHEN** a runner takes the phase after the pause, and the server can read the state
- **THEN** the server decides the claim, and a job that runs has no reason

#### Scenario: A freeze stops the job after the pause

- **WHEN** a runner takes the phase after the pause while a change freeze stops it
- **THEN** the job goes back to queued, and the reason of the wait for the storage is gone

#### Scenario: The storage does not answer for all tries

- **WHEN** the sixth try fails
- **THEN** the job fails before a provider call with a reason that names the failed read and the number of tries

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
