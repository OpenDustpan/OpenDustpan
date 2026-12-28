## MODIFIED Requirements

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
- **WHEN** a restore puts back a backup that holds this job, with version A or with another state of the unit
- **THEN** the restore ends the job, and no dispatch happens

#### Scenario: State unchanged
- **GIVEN** an approved plan that read version A
- **WHEN** no state write and no restore happens before the dispatch
- **THEN** the apply runs

## ADDED Requirements

### Requirement: A restore ends each open job that can change resources

A restore SHALL end each open apply, each open destroy and each open write-back that is not yet in git, in the transaction that makes the restored data live. The job SHALL end `canceled` when no runner had it, and `failed` in each other case, except that a job with a pending cancel whose change did not begin SHALL end `canceled`. When the change of the job began, its reason SHALL say that the result is not known. The commit of a write-back is its change. Each ended job SHALL have one audit entry that names it. A plan, a refresh and a drift check SHALL stay open.

#### Scenario: Canceled after the backup

- **GIVEN** a backup with a queued apply that a person canceled after the backup
- **WHEN** an operator restores the backup
- **THEN** the job is `canceled`, no runner can claim it, and its reason says to start a new job

#### Scenario: Backup during an apply

- **GIVEN** a backup that was made after the change of an apply began
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, and its reason says that the result is not known

#### Scenario: Plan in the backup

- **GIVEN** a backup with a queued plan
- **WHEN** an operator restores the backup
- **THEN** the plan stays queued and runs

#### Scenario: Mark of the restore

- **WHEN** a person reads a job that was open in the backup
- **THEN** the field `restored` names the time of the restore and the state of the job in the backup

### Requirement: A restore ends the proxy logs of a job that it ends

When a restore ends a job, it SHALL end the open proxy logs of the current phase at the same time, and SHALL write the audit entry of the phase in the same transaction.

#### Scenario: Backup during a phase with a job proxy

- **GIVEN** a backup with a running apply whose proxy log is open
- **WHEN** an operator restores the backup
- **THEN** the proxy log has an end time, and the audit log has one entry with the counts of the phase

### Requirement: A restore starts the cleanup of a write-back that it ends

When a restore ends a write-back that a claim had, whose delivery is a review request, it SHALL start the cleanup of the job in the same transaction, as each other end without success does. The cancel of the operations of the job SHALL NOT end that cleanup. A direct push SHALL stay, and the reason of the job SHALL name its trailer.

#### Scenario: Backup during a write-back

- **GIVEN** a backup with a running write-back that has an intent for its commit and a review request as its delivery
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, and the cleanup closes the review request and deletes the branch

#### Scenario: Merged after the backup

- **GIVEN** the same backup, and a person who merged the review request after the backup
- **WHEN** an operator restores the backup
- **THEN** the cleanup changes nothing on the Git host, and the job says why

### Requirement: A late report after a restore changes nothing and keeps its result

The server SHALL refuse each request of a runner for a job that a restore ended or removed, and the refusal SHALL say so. For a step end and a finish with a valid proof, the server SHALL write one audit entry with the exit code or the outcome, also when the lease of the claim passed. The entry SHALL hold no message of the runner. The rate limit of the session SHALL apply. The server SHALL keep no row for a step that the job does not have.

#### Scenario: Step end after the restore

- **GIVEN** a runner that works on an apply while a restore ends it
- **WHEN** the runner reports the exit code 1 of a step
- **THEN** the server refuses the report, the job does not change, and one audit entry with the outcome denied holds the exit code

#### Scenario: Forged report

- **WHEN** a report of such a job has a proof that does not verify
- **THEN** no audit entry holds its result

### Requirement: A job of a backup gets no apply claim after a restore

After a restore, the server SHALL refuse an apply claim of a job that the restore ended or removed, whatever base version the claim names. Each of these layers SHALL refuse it alone: the job token ends, the operation of the job ends, the claims of the backup are gone, and the claims route reads the job.

#### Scenario: Claim on the restored version

- **GIVEN** a job that a restore ended and a job token that still passes
- **WHEN** the job registers a claim on exactly the restored version
- **THEN** the server refuses the claim, stores none, and writes one audit entry with the outcome denied
