## ADDED Requirements

### Requirement: Start of a change hold

The server SHALL store a change hold on the unit ID in the transaction that records the start of a step that changes resources.

#### Scenario: Recorded start

- **WHEN** a runner records the start of a step that changes resources
- **THEN** the hold of the job and the phase exists when the record exists, and neither exists without the other

#### Scenario: Plan

- **WHEN** a runner records the start of a step that changes nothing
- **THEN** no hold exists

### Requirement: End of a change hold

The server SHALL end a change hold only for a signed result of the phase before the end of its lease, when each changing step ended with an exit code of its own process and the server stored the durable final state of the attempt, or for the release by a person.

#### Scenario: Success in time

- **WHEN** the server accepts the signed success of the phase, with no mark of a lost lease, each changing step ended with an exit code of its own process, and the attempt stored a durable final state
- **THEN** the hold ends in the transaction that ends the phase, and a next apply can start

#### Scenario: Failure in time

- **WHEN** the server accepts the signed failure of the phase, each changing step that began ended with an exit code of its own process, and the attempt stored a durable final state
- **THEN** the hold ends, and a next apply can start

#### Scenario: No state after the apply

- **WHEN** the signed result is in time with each changing step ended by its own exit code, and the attempt stored no state version after the step began
- **THEN** the hold stays open with the opening code `final-state-missing`, and the reason of the job says "no state was stored after the apply"

#### Scenario: Refused final state

- **WHEN** the last state write of the attempt after the changing step began is refused by the server
- **THEN** the hold stays open with the opening code `final-state-refused`, and the job keeps its recorded result

#### Scenario: Recovery file kept or lost

- **WHEN** the signed finish reports a kept or lost recovery file of a changing step, even when the attempt stored a state version
- **THEN** the hold stays open, and the job keeps its recorded result

#### Scenario: Refresh under a missing final state

- **WHEN** a refresh job of a unit whose hold opened for a missing or refused final state succeeds
- **THEN** the hold stays open, and the next changing job stays queued

#### Scenario: Lost lease

- **WHEN** the finish says that the launcher lost its lease, whatever result it reports, while the claim is live on the server
- **THEN** the job keeps the reported result, and the hold stays open

#### Scenario: Killed step in a success

- **WHEN** a signed success comes for a phase in which a signal ended a changing step, or the launcher lost its process
- **THEN** the hold stays open

#### Scenario: Any other end

- **WHEN** the lease ends, the runner gives the phase back, a person cancels the job, another runner takes the phase, or a reconcile ends the job after a recorded start
- **THEN** the hold stays open

#### Scenario: Lock that the tool released

- **WHEN** the tool released the state lock and the end of the phase is not confirmed
- **THEN** the hold stays open

#### Scenario: Apply with a claim only

- **WHEN** the apply held only an apply claim, and the claim ended
- **THEN** the hold stays open and stops the next claim

#### Scenario: Drift check

- **WHEN** a drift check of a held unit succeeds
- **THEN** the hold stays open

### Requirement: Writes on a held unit

The server SHALL refuse each new state lock, each new apply claim, each state write without a lock, each start of a changing Pulumi update and each delete of a unit while a hold blocks it, in the transaction of that write.

#### Scenario: Each write path

- **WHEN** a caller uses any of these paths on a held stack or workspace
- **THEN** the server changes nothing and answers 409 with the unit, the job and the command of the release

#### Scenario: Live job with a claim only

- **WHEN** a job holds only an apply claim, its changing step runs, and another caller asks for the state lock or deletes the unit
- **THEN** the server refuses the call

#### Scenario: Unreadable hold

- **WHEN** the server cannot read or decode the hold
- **THEN** it refuses the write

#### Scenario: Job on a held unit

- **WHEN** a job reaches its apply or destroy phase on a held unit
- **THEN** the job waits with the reason `change-hold`, and no runner gets the phase

#### Scenario: Read and plan

- **WHEN** a caller reads the state, a job runs a plan or a preview, or a person runs `pulumi preview` or `tofu plan -lock=false` on a held unit
- **THEN** the call works as before

#### Scenario: State lock of a plan job

- **WHEN** a job in a phase that changes nothing asks for the state lock of its held workspace
- **THEN** the job gets the lock, and the server refuses each state write under that lock

#### Scenario: State lock of a person's plan

- **WHEN** a person runs `tofu plan` with the state lock on a held workspace
- **THEN** the server refuses the lock with the text of the hold

#### Scenario: Renamed unit

- **WHEN** a person renames the held unit
- **THEN** the hold still stops each write

#### Scenario: Concurrent applies

- **WHEN** two applies hold claims that share nothing, and one of them ends with no confirmed end
- **THEN** the other one saves its state, and no new claim starts

### Requirement: Release of a change hold

The server SHALL release a change hold only for a person with `unit:write-forced` who gives a reason and names the jobs of the holds.

#### Scenario: Release

- **WHEN** such a person releases the hold
- **THEN** the hold and the state lock that its job left are gone in one transaction, with one audit entry that has the person, the reason and the jobs

#### Scenario: Old file after the release

- **WHEN** a person released the hold of a workspace, and a caller uploads a state file from before the release
- **THEN** the server refuses the upload, because the release wrote a state version with a new lineage

#### Scenario: Caller that is not a person

- **WHEN** a job token, a service, a workload or an agent sends the release, also with a grant of the action
- **THEN** the server answers 403, keeps the hold and writes an audit entry with the outcome denied

#### Scenario: Missing action

- **WHEN** a person without `unit:write-forced` sends the release, for example with only `unit:manage`
- **THEN** the server answers 403, keeps the hold and writes an audit entry with the outcome denied

#### Scenario: Another hold

- **WHEN** the open holds are not the ones that the request names
- **THEN** the server answers 409 and changes nothing

#### Scenario: Another holder

- **WHEN** another apply has a live claim or a state lock on the held unit
- **THEN** the server refuses the release with 409, names that holder and changes nothing

#### Scenario: Old lock of another holder

- **WHEN** a held unit has the state lock of another holder, and a person with `unit:write-forced` sends the force-unlock with a reason
- **THEN** that lock is gone, the hold stays, and the person can release the hold next

#### Scenario: Result after a restore

- **WHEN** a restore opened the hold, and the signed success of the old job arrives while its lease is live
- **THEN** the hold stays open

#### Scenario: Unlock of a tool

- **WHEN** a person runs `tofu force-unlock` or `pulumi cancel` on a held unit
- **THEN** the server refuses it and names the command of the release

### Requirement: Report of a change hold

The server SHALL show an open hold in the job document and the unit document, and send one notification for each opening.

#### Scenario: Job document

- **WHEN** a person reads a job whose end is not confirmed
- **THEN** `state` is `failed`, `outcome` is `unknown`, and the document has the code, the time and the reason of the hold

#### Scenario: Notification

- **WHEN** a hold opens, also when the only runner died and no other runner polls
- **THEN** the server sends one event `job.end-not-confirmed` with the severity critical, and writes one audit entry with the reason code

### Requirement: Change holds after a restore

The server SHALL keep the change holds of the installation at a restore, take a hold from the backup only when the installation has no row for it, and list the held units in the result.

#### Scenario: Hold after the backup

- **WHEN** a hold opened after the backup, and an operator restores that backup
- **THEN** the hold still blocks

#### Scenario: Released after the backup

- **WHEN** a person released a hold after the backup, and an operator restores that backup
- **THEN** the hold does not come back

#### Scenario: New installation

- **WHEN** an operator restores the backup into a new installation
- **THEN** each hold of the backup that did not end blocks
