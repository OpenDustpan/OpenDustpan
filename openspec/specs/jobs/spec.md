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
- **WHEN** a restore puts back a backup that holds this job, with version A or with another state of the unit
- **THEN** the restore ends the job, and no dispatch happens

#### Scenario: State unchanged
- **GIVEN** an approved plan that read version A
- **WHEN** no state write and no restore happens before the dispatch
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

### Requirement: A log redaction writes the next version and shreds the older one
When a principal with `unit:redact` redacts a step log version by substitution, the server SHALL write the result as the next version with a new item key. It SHALL then redact the older version in one fenced transaction: mark it redacted, shred its item key, append the redaction record and write the audit entry. The audit entry and the job record SHALL hold the match count and the hashes, and SHALL NOT hold the given text.

#### Scenario: Redact a secret
- **GIVEN** a step log of an ended step that holds the text `hunter2` three times
- **WHEN** a principal with `unit:redact` redacts that text from the version with a reason
- **THEN** the answer carries the next version and 3 matches, the log route returns the log with `[redacted]` in place of the text, and the older version answers `secret.ErrShredded` to every read

#### Scenario: The audit entry holds no text
- **GIVEN** the redaction of `hunter2`
- **WHEN** the audit log is read
- **THEN** one entry with the action `unit:redact` names the job, both versions, 3 matches and the reason, and no field of it holds `hunter2`

#### Scenario: Both versions stay in the record
- **GIVEN** a redacted log version
- **WHEN** the job is read
- **THEN** the step record names the next version as `log` and the older version in `earlier`, each with its size, hash and time, and the older version has a `redactedAt` time

### Requirement: A failed redaction changes nothing
If the audit write, the redaction record, the item key shred or the fence check fails, then the server SHALL leave the older version readable and SHALL NOT mark it redacted.

#### Scenario: The audit write fails
- **GIVEN** a redaction whose audit write fails
- **WHEN** the redaction runs
- **THEN** the older version stays readable, its item key stays usable and no redaction record exists

#### Scenario: Fence moved
- **GIVEN** a redaction with a fence that the namespace moved past
- **WHEN** the redaction runs
- **THEN** it answers `namespace.ErrFenced` and writes nothing

### Requirement: A retry redacts only the older version
If the next version exists and the older version is not redacted, then a repeat of the same request SHALL redact only the older version and SHALL NOT write another version.

#### Scenario: Retry after a failure
- **GIVEN** a log with a next version and an older version that is not redacted
- **WHEN** the principal sends the request again
- **THEN** the older version is redacted, the log has no third version and the answer carries the matches of the first call

### Requirement: Refusals of a log redaction
The server SHALL refuse a redaction of the log of a step that runs with `history.ErrInProgress`, a version that is already redacted with `history.ErrRedacted`, and the current version with `history.ErrLatest`, each before any write.

#### Scenario: Open step
- **WHEN** a principal redacts the log of a step that runs
- **THEN** the answer is 409 `job.wrong-state` and nothing is written

#### Scenario: Already redacted
- **WHEN** a principal redacts a version that is redacted
- **THEN** the answer is 409 `job.wrong-state` and nothing is written

#### Scenario: Unknown version
- **WHEN** the version ID is not a log version of the job
- **THEN** the answer is 404 `job.not-found`

### Requirement: Redaction of a plan
The job artifact store SHALL redact the plan of a job that ended through `history.Redactor` with the same transaction, and SHALL refuse the plan of a job that has not ended with `history.ErrInProgress`.

#### Scenario: Plan of an ended job
- **WHEN** the plan of an ended job is redacted through the port
- **THEN** its item key is shredded, a redaction record exists and a read of the plan answers `secret.ErrShredded`

#### Scenario: Plan of a running job
- **WHEN** the plan of a job that has not ended is redacted
- **THEN** the port answers `history.ErrInProgress` and writes nothing

### Requirement: Who may redact
The server SHALL allow `unit:redact` only to a principal that holds it by a stored grant of a role of the family `data`. The built-in roles `viewer`, `writer`, `maintainer` and `planner` SHALL NOT hold it.

#### Scenario: Administrator
- **WHEN** a principal with the built-in role `admin` on the namespace redacts
- **THEN** the redaction passes the policy check

#### Scenario: Writer
- **WHEN** a principal with the role `writer` redacts
- **THEN** the answer is 403 `access.denied` and nothing is written

#### Scenario: Read only
- **WHEN** a principal with `job:read-logs` and without `unit:redact` redacts
- **THEN** the answer is 403 `access.denied`

### Requirement: A new job acts only on a unit of its fence namespace

When the job store creates a job, it SHALL read the namespace of the live unit with the unit ID of the job in the same transaction, and SHALL refuse the job and write nothing when that namespace is not the namespace of the fence or when no live unit has that ID.

#### Scenario: A unit ID of another namespace
- **WHEN** a caller creates a job with the fence of namespace `acme` and a unit reference that names `acme` with the unit ID of a unit in namespace `beta`
- **THEN** the store refuses the job as invalid, and no job, operation or audit entry is written in either namespace

#### Scenario: An unknown unit ID
- **WHEN** a caller creates a job with a unit ID that names no live unit
- **THEN** the store refuses the job as invalid and writes nothing

### Requirement: A refused code location writes a denial entry

The server SHALL write a denied audit entry when a job start or a drift check start names a code location whose repository the server refuses. The entry SHALL name the caller, the action `unit:run-plan`, the unit of the request and the reason "the repository of the code location is not valid". The entry SHALL NOT hold the repository. The answer SHALL stay 400 with the code `job.invalid`, and the job service SHALL NOT get the request.

#### Scenario: Repository with credentials
- **WHEN** a caller starts a job or a drift check with a repository URL that holds a user name or a password
- **THEN** the server answers 400 `job.invalid` and writes one denied entry with the fixed reason and without the URL

#### Scenario: Repository with an address as its host
- **WHEN** a caller starts a job or a drift check with an https repository URL whose host is an IP address, a number or `localhost`
- **THEN** the server answers 400 `job.invalid` and writes one denied entry with the fixed reason and without the URL

### Requirement: The server starts jobs only of a tool that a runner runs

The server SHALL refuse the start of a job of a unit whose tool has no e2e step and no runner that runs its CLI. In this version, the server SHALL start jobs only of OpenTofu workspaces. A start of a job of a Pulumi stack SHALL fail with 422 and the code `job.unsupported`, SHALL store no job, and SHALL write a denied audit entry. The check SHALL be an allowlist of tools, so that an unknown tool is refused too.

#### Scenario: A plan of a Pulumi stack
- **WHEN** a caller with `unit:run-plan` on a live Pulumi stack starts a plan job of the stack
- **THEN** the server answers 422 with the code `job.unsupported`, stores no job, and writes a denied audit entry with the reason "the server cannot start this job"

#### Scenario: A plan of an OpenTofu workspace
- **WHEN** a caller with `unit:run-plan` on a live OpenTofu workspace starts a plan job of the workspace
- **THEN** the planner passes the tool check and the job starts as before

### Requirement: The job list names each damaged row

The job list SHALL answer, for each stored job row of the page that the server cannot decode and whose unit the caller may list, the job ID, the kind of the damage, the state of the row and the unit. Each value SHALL come from a column of the row or from the inventory, and never from the body of the row. The count `damaged` SHALL equal the number of these entries.

#### Scenario: A damaged row of a unit that the caller may list
- **WHEN** a caller who may list the unit of a damaged job row lists the jobs of the namespace
- **THEN** the answer has the row in `damagedJobs.rows` with its ID, its reason, its state and its unit, and not in `jobs`

#### Scenario: A damaged row of a unit that the caller may not list
- **WHEN** a caller who may not list the unit of a damaged job row lists the jobs of the namespace
- **THEN** the answer has neither the row in `damagedJobs.rows` nor the row in the count `damaged`

### Requirement: The refusal of a damaged job names its unit

When the server refuses a request for a job whose stored body it cannot read, and the caller has `job:read` on the unit of the job, the 409 `job.damaged` SHALL name in `errorArgs` the unit with its ID, its tool and its name, and the state of the row. The unit SHALL come from the unit ID column of the row and the inventory, and the state from the state column, never from the body. For a deleted unit, the right is `job:read` on the namespace, and the answer SHALL have the ID and `deleted`, with an empty tool and name. The server SHALL leave out a state that it does not know. A caller without `job:read` on the unit SHALL get the answer for an unknown job.

#### Scenario: A caller who may read the job
- **WHEN** a caller with `job:read` on the unit of a damaged job reads the job
- **THEN** the server answers 409 `job.damaged` with the unit of the inventory and the state of the row

#### Scenario: A caller who may not read the job
- **WHEN** a caller without `job:read` on the unit of a damaged job reads the job
- **THEN** the server answers the same 404 as for an unknown job, with no unit

#### Scenario: The unit of the damaged job is deleted
- **WHEN** a caller with `job:read` on the namespace reads a damaged job whose unit is deleted
- **THEN** the 409 has the ID of the unit and `deleted`, and no name
- **AND** a caller with `job:read` on another unit only gets the 404 for an unknown job

#### Scenario: A false unit name in the damaged body
- **WHEN** the damaged body holds a unit name that is not the name of the unit
- **THEN** the answer has the name of the inventory, and not the name in the body

### Requirement: A restore ends each open job that can change resources

A restore SHALL end each open apply, each open destroy and each open write-back that is not yet in git, in the transaction that makes the restored data live. The job SHALL end `canceled` when no runner had it, and `failed` in each other case, except that a job with a pending cancel whose change did not begin SHALL end `canceled`. When the job was running or canceling in a phase that changes resources, state or the code in git at the time of the swap, or when its change had begun, the job SHALL end `failed` also when the backup holds it as waiting. When the change of the job began, its reason SHALL say that the result is not known. The commit of a write-back is its change. Each ended job SHALL have one audit entry that names it. A plan, a refresh and a drift check SHALL stay open, and SHALL have no field `restored.live`.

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

#### Scenario: Change that began after the backup

- **GIVEN** a backup with a queued apply, and a runner that began its step `apply` after the backup
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, its reason names the step and says that the result is not known, and `restored.live` holds the state `running` and the step

#### Scenario: Live record that does not decode

- **GIVEN** a queued apply in the backup, and a live record of that job that does not decode
- **WHEN** an operator restores the backup
- **THEN** the restore succeeds, the job is `failed`, and `restored.live` holds the state `unknown`

#### Scenario: No change ran

- **GIVEN** a backup with a queued apply that no runner had at the time of the swap
- **WHEN** an operator restores the backup
- **THEN** the job is `canceled` and has no field `restored.live`

#### Scenario: Commit that began after the backup

- **GIVEN** a backup with a queued write-back whose commit began after the backup, and whose executor gave it back
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, its reason names the branch and the trailer of the job, and `restored.live` holds the branch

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
