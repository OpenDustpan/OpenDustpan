## ADDED Requirements

### Requirement: A job that changes a unit stops an enter without force

While a job is `dispatched`, `running` or `canceling` in a phase that changes resources, state or the code in git, the server SHALL refuse to enter maintenance mode without `force`, and SHALL name the ID, the stable unit ID and the unit label (when the unit exists) of each such job. A damaged job row or a hold whose ownership is not known SHALL count as changing work, with a conservative hold, and the server SHALL NOT guess a plan phase or a released lock.

#### Scenario: Apply phase
- **WHEN** a job runs its apply phase and an operator starts a restore without `force`
- **THEN** the restore ends failed with the code `maintenance.active-work`, names the job and its stable unit ID, and no live data changes

#### Scenario: Deliver phase
- **WHEN** a write-back job runs its deliver phase and an operator starts a restore without `force`
- **THEN** the restore ends failed and names the job and its stable unit ID

#### Scenario: Plan phase
- **WHEN** the only active job runs its plan phase
- **THEN** the job does not stop the enter

#### Scenario: Unreadable row
- **WHEN** the row of a job in an apply phase does not decode and the request has no `force`
- **THEN** the restore ends failed and names the ID and the stable unit ID of the job

#### Scenario: Unreadable row in a plan phase
- **WHEN** the row of a job in a plan phase does not decode
- **THEN** the server keeps a conservative hold: the row stops the enter without `force`, is named with its ID and stable unit ID, and is not guessed as a plan phase

#### Scenario: Missing ownership
- **WHEN** a lock or an update has no readable job owner
- **THEN** the server keeps a conservative hold and treats the work as unresolved, and does not guess that the lock is released

#### Scenario: Change of the audit chain
- **WHEN** a person approves a change of the audit chain while a job runs its apply phase
- **THEN** the server refuses the approval, names the job, and stays in normal mode

### Requirement: The maintenance route cancels no job

`POST /maintenance/enter` SHALL refuse while a job is active in a phase that changes a unit, also with `force`, and SHALL NOT cancel the job, cancel an update or release a lock before that refusal.

#### Scenario: Forced enter with a job and an update
- **WHEN** a job runs its apply phase, a user runs an update, and an operator sends a forced enter
- **THEN** the server answers 409, names the job, cancels neither the job nor the update, and releases no lock

### Requirement: Bounded wait

When a restore with `force` runs, the server SHALL close admission durably before it enumerates the jobs, SHALL cancel each active job one time in the normal way before it enters maintenance mode, SHALL allow the final saves of a job in its grace, and SHALL wait for the jobs until one persisted deadline: the stored start of the wait plus the longest applicable grace plus the report time. The server SHALL NOT request a second cancel for a job that a previous restore canceled, and SHALL NOT wait past the bound from that job's first cancel. A takeover SHALL keep the stored start and deadline and SHALL NOT restart the clock. A job that no runner holds SHALL end at the cancel and SHALL cause no wait. A damaged row, a lost runner and a failed cancel SHALL NOT make the wait longer and SHALL NOT become success.

#### Scenario: The tool saves its state
- **WHEN** a runner applies a change and the tool ends inside its grace
- **THEN** the server records the end of the job and its last state before it enters maintenance mode

#### Scenario: Dispatched job
- **WHEN** no runner has claimed the job
- **THEN** the cancel ends the job at once and the restore does not wait for it

#### Scenario: Takeover
- **WHEN** another instance takes over the restore during the wait
- **THEN** the stored start and deadline do not change and the wait does not get a new clock

#### Scenario: Cancel of the restore
- **WHEN** an operator cancels the restore during the wait
- **THEN** the wait ends, the live data does not change, the server stays in normal mode, and the fence does not advance

#### Scenario: Save after a canceled restore
- **WHEN** an operator cancels the restore during the wait and the tool then saves its state in its grace
- **THEN** the server stores the state, and no failover version changed

#### Scenario: Stop with no finish write
- **WHEN** the worker of the restore stops for good during the wait and the sweep marks the restore `failed`
- **THEN** no failover version changed, and the tool saves its state in its grace

#### Scenario: Lock of a job
- **WHEN** a job holds the lock of its workspace during the wait
- **THEN** the server does not release the lock, not before the deadline and not after it, and the restore names the unit in a warning

#### Scenario: Pulumi update of a job
- **WHEN** a Pulumi update that a job started still runs at the deadline
- **THEN** the enter does not cancel the update, the restore goes on and names the stack in a warning, and the lease of the update can write nothing after the restore

#### Scenario: Log after a canceled wait
- **WHEN** an operator cancels the restore during the wait
- **THEN** the audit log holds the entries of the wait, each canceled job and the end of the restore

#### Scenario: Second start after a cancel
- **WHEN** an operator cancels a waiting restore and starts a second one with `force`
- **THEN** the jobs stay canceled, the server cancels them no second time, and the wait for each one ends at the bound from its first cancel

#### Scenario: Check only
- **WHEN** the restore is check-only
- **THEN** the server cancels no job, does not wait, and refuses no start

#### Scenario: Unavailable store
- **WHEN** the store does not answer during the wait for all attempts of the step
- **THEN** the restore ends failed before the swap, no live data changes, and no failover version changes

### Requirement: Lock of a job with no result after the swap

When the old live data or the restored data holds the workspace lock of a job whose phase changes the unit, a lock whose job row is missing or damaged, a lock whose ownership is not known, or a lock that a restore set, the server SHALL set a marked lock on the restored workspace in the transaction of the swap. For a Pulumi stack under ADR 213 decision 10 and ADR 439 decision 1, the server SHALL set a marked manual lock on the restored stack from the old data and the backup. The locks SHALL name the restore and the job by stable IDs. The restore SHALL carry unresolved holds through the swap for both engines. Lost runners, damaged rows and failed cancellations SHALL NOT turn an unresolved hold into success.

#### Scenario: Lock through the TFE API
- **WHEN** a job holds the lock of a workspace through the TFE API at the deadline, and the backup holds the workspace with no lock
- **THEN** the restored workspace has a marked lock, its reason names the restore and the job, and the warning `job-locks-kept` names the workspace

#### Scenario: Lock through the HTTP backend
- **WHEN** a job holds the lock of a workspace through the HTTP backend at the deadline
- **THEN** the restored workspace has a marked lock that names the job

#### Scenario: Lock only in the backup
- **WHEN** a backup that holds the lock of a job in its apply phase is restored to a new server
- **THEN** the restored workspace has a marked lock that names the job

#### Scenario: Second restore
- **WHEN** a second restore runs before a person released the marked lock, and its backup holds the same job in its plan phase
- **THEN** the workspace has a marked lock after it, and the reason names the first restore and the job

#### Scenario: Later enter
- **WHEN** an operator enters maintenance mode, with or without `force`, while a workspace has a marked lock and no other work is active
- **THEN** the server enters maintenance mode, and the marked lock stays

#### Scenario: Workspace that is not in the backup
- **WHEN** the backup does not hold the workspace
- **THEN** the server sets no lock, and the warning `job-locks-lost` names the workspace, its stable ID and the job

#### Scenario: Workspace that was made again
- **WHEN** the backup holds another workspace with the same name
- **THEN** the server sets no lock on it, and the warning says that a workspace with this name exists

#### Scenario: Pulumi stack
- **WHEN** a Pulumi update of a job still ran at the deadline, and the backup is older than the update
- **THEN** the restored stack has a manual lock with a mark, and its reason names the restore and the job

#### Scenario: Old job of a Pulumi stack
- **WHEN** the backup holds the job as running, and the job starts an update of the stack with its old token
- **THEN** the server refuses the start, although the phase started before the lock

#### Scenario: Pulumi stack with a manual lock of a person
- **WHEN** the restored stack already has a manual lock
- **THEN** the lock keeps its holder and its reason and gets the mark, and the warning names the stack and the job

#### Scenario: Pulumi stack in a locked collection
- **WHEN** the collection or the namespace of the stack has a manual lock
- **THEN** the stack gets its own marked lock

#### Scenario: Pulumi stack that is not in the backup
- **WHEN** the backup does not hold the stack
- **THEN** the server sets no lock, and the warning `job-locks-lost`, the alert and an audit entry name the stack, its stable ID and the job

#### Scenario: Pulumi update in the backup
- **WHEN** the backup holds the running update of a job
- **THEN** the update stays `running` with an expired lease and holds its stack, and the stack has a manual lock with a mark

#### Scenario: Plan lock
- **WHEN** a job in its plan phase holds the lock of a workspace at the swap
- **THEN** the restored workspace is not locked

#### Scenario: Missing ownership
- **WHEN** a lock or an update has no job row or a damaged job row
- **THEN** the swap sets a marked lock from the old data or the backup, and does not guess that the hold ended

#### Scenario: Lost runner or failed cancel
- **WHEN** a runner is lost or a cancel fails before the deadline
- **THEN** the unresolved hold stays, no warning or audit entry says the job succeeded, and only a force-unlock ends the lock

#### Scenario: Missing unit
- **WHEN** the backup does not hold the unit of a held job
- **THEN** the server sets no lock, and the warning, the alert and the audit entry stay and name the job and the stable unit ID

### Requirement: Only a force-unlock ends a marked lock

The server SHALL refuse a normal unlock and each state write under a marked lock, whoever asks, with a denial entry. Only a force-unlock with `unit:write-forced` SHALL release the lock. For a marked manual lock, the server SHALL refuse the holder's removal and a removal with `unit:manage` alone, with a denial entry.

#### Scenario: Release of a marked manual lock
- **WHEN** a person with `unit:manage` and without `unit:write-forced`, or the holder of the lock, removes the marked manual lock of a stack
- **THEN** the server refuses the removal with a denial entry, and the lock stays

#### Scenario: Apply after the restore
- **WHEN** a person runs `tofu apply` on a workspace with a marked lock
- **THEN** the server refuses the lock, and the answer holds the reason

#### Scenario: Old job token
- **WHEN** the job of the lock unlocks or writes state through the TFE API with its old token
- **THEN** the server refuses it, and the workspace stays locked

#### Scenario: Old lock ID
- **WHEN** the tool of the job writes state or unlocks through the HTTP backend with its old lock ID
- **THEN** the server refuses it, and the workspace stays locked

#### Scenario: Subject of the holder
- **WHEN** an administrator tries to create a principal with the subject of the holder
- **THEN** the server refuses the subject

#### Scenario: Release
- **WHEN** a person with `unit:write` only unlocks the workspace, and then a person with `unit:write-forced` force-unlocks it
- **THEN** the first request is refused with a denial entry, and the second one releases the lock with an audit entry

#### Scenario: Client-encrypted state
- **WHEN** a person with `unit:write-forced` force-unlocks a workspace with a client-encrypted state, and a forced-write switch is off
- **THEN** the server refuses it and names the switches

### Requirement: Alert for a job with no result

After the swap, the server SHALL send one alert of high severity for each marked lock and for each unit that could not get one, also when the unit is missing, and SHALL show the mark in the API of the workspace until the force-unlock.

#### Scenario: Alert
- **WHEN** a restore sets one marked lock and cannot set another one
- **THEN** the notification sinks get one event for each unit

#### Scenario: Missing unit
- **WHEN** the unit of a held job is missing after the restore
- **THEN** the alert still goes to the notification sinks and names the job and the stable unit ID

#### Scenario: Late result
- **WHEN** after a restore, a runner sends the result of a job that the restore ended or that the restored data does not hold
- **THEN** the server refuses it and writes an audit entry with the job, the exit code, the time, and whether the state was stored

### Requirement: Restore does not wait longer than its deadline

A restore with `force` SHALL NOT wait for a job after the deadline, whatever the state of the jobs, and SHALL name each job that is left in a warning and in an audit entry. A restore that a database error ends before maintenance mode SHALL change no live data, and a store that does not answer SHALL abort the restore before the swap. A damaged row, a lost runner and a failed cancel SHALL NOT become success.

#### Scenario: Lost runner
- **WHEN** the runner of a job is gone and the job stays `canceling` until the deadline
- **THEN** the restore goes on at the deadline, the warning `jobs-left-running` and the audit entry name the job, and the hold stays unresolved

#### Scenario: Unreadable row with force
- **WHEN** the only active job has a row that the server cannot read
- **THEN** the server tries one time to cancel the job, the restore does not wait for it, a row that stays is in the warning `jobs-unreadable` with its stable unit ID, and it does not become success

#### Scenario: Failed cancel
- **WHEN** each cancel of a job fails while the database answers
- **THEN** the restore goes on at the deadline, and the warning `jobs-not-canceled` and the audit entry name the job

#### Scenario: More errors than the attempts of a step
- **WHEN** the list of the jobs or a cancel fails 6 times while the database answers
- **THEN** the restore does not end failed for that reason

#### Scenario: Database down
- **WHEN** the database does not answer for all attempts of the step
- **THEN** the restore ends failed before the swap, and no live data and no failover version changed

#### Scenario: The list fails
- **WHEN** the list of the jobs fails while the database answers
- **THEN** the restore goes on with the warning `job-list-failed`

#### Scenario: Unusable deadline
- **WHEN** the stored deadline is in the year 9999
- **THEN** the restore treats the wait as ended and goes on

#### Scenario: Maintenance mode already on
- **WHEN** the restore finds maintenance mode on while a job holds a lock
- **THEN** the step does not wait, names the active job, keeps the warning `job-locks-kept`, and ends before the swap without advancing the fence

### Requirement: Durable admission closes before enumeration

A restore with `force` that is not check-only SHALL store its hold before its first list of the jobs, also when no job is active. While that restore is `checking` or `applying`, the server SHALL NOT dispatch a phase that changes resources, state or the code in git, and SHALL NOT dispatch any phase of an OpenTofu job. The job SHALL stay `queued` with the wait reason `restore`.

#### Scenario: Start during the wait
- **WHEN** a person starts an apply phase during the wait
- **THEN** the job is `queued` with the wait reason `restore`, and no runner gets it

#### Scenario: Break-glass
- **WHEN** a job with a break-glass for a freeze reaches its apply phase during the wait
- **THEN** the phase does not dispatch

#### Scenario: Pulumi plan during the wait
- **WHEN** a person starts a plan job of a stack, or runs `pulumi preview`, during the wait
- **THEN** the plan phase dispatches, and the preview starts

#### Scenario: OpenTofu plan during the wait
- **WHEN** a drift schedule starts a plan job of a workspace during the wait
- **THEN** the job is `queued` with the wait reason `restore`, the schedule counts no failed check, and the plan dispatches after the restore

#### Scenario: No active job
- **WHEN** a forced restore finds no job, and users start updates again and again
- **THEN** the server refuses the starts, and the restore enters maintenance mode with its first attempt

#### Scenario: Dispatch in flight
- **WHEN** a dispatch read no hold and did not commit when the restore stores its wait
- **THEN** the first list of the restore names its job, and the enter canceled no update before that list

#### Scenario: The restore ends before the swap
- **WHEN** the restore fails or is canceled before the swap
- **THEN** the reconcile schedule dispatches the queued job after the row of the restore ended

### Requirement: No new update and no new lock during the wait

While a restore with a stored wait is `checking` or `applying`, the server SHALL refuse the start of an update that changes a stack and a new lock of a workspace, and SHALL name the restore as the reason. An update or a run that already started SHALL be able to save its state and to end. The 503 answer SHALL keep the fields that the real tool CLIs decode.

#### Scenario: Update during the wait
- **WHEN** a person runs `pulumi up` during the wait
- **THEN** the server answers 503 `restore.waiting`, writes a denial entry, and starts no update

#### Scenario: Run during the wait
- **WHEN** a person runs `tofu apply` during the wait
- **THEN** the server answers 503 `restore.waiting`, writes a denial entry, and takes no lock

#### Scenario: Plan of a person with OpenTofu
- **WHEN** a person runs `tofu plan` during the wait
- **THEN** the server answers 503 `restore.waiting`, writes a denial entry, and takes no lock

#### Scenario: Update that already runs
- **WHEN** an update started before the wait saves a checkpoint and ends during the wait
- **THEN** the server accepts both

#### Scenario: Many starts
- **WHEN** users start updates again and again during the wait
- **THEN** the restore enters maintenance mode at the latest at the deadline

### Requirement: The wait is visible

While a restore waits for jobs, the server SHALL answer the start and the end of the wait and the jobs in the restore resource, and `opendustpan restore` SHALL print them. `jobWait` SHALL be absent before the hold starts, for a restore with no `force` and for a check-only restore.

#### Scenario: Read during the wait
- **WHEN** an operator reads the restore during the wait
- **THEN** `jobWait` holds `until`, `waiting` true and each job with its stable unit ID and its unit when the unit exists

#### Scenario: Many jobs
- **WHEN** the restore waits for 101 jobs
- **THEN** `jobs` holds 100 jobs and `moreJobs` is 1

#### Scenario: CLI
- **WHEN** the list of the jobs changes during the wait
- **THEN** the command prints one line with the count, the end of the wait and the jobs

#### Scenario: No wait
- **WHEN** the restore has no `force`, is check-only, or has not stored its hold yet
- **THEN** the restore resource has no `jobWait`

### Requirement: Each cancel has a record

When a forced restore cancels a job, the server SHALL write an audit entry that names the job, the restore and the person who asked for it. After the swap, the audit log SHALL name the canceled jobs and the jobs that were left.

#### Scenario: After the swap
- **WHEN** a forced restore canceled one job and left another one, and the swap replaced the audit log
- **THEN** the entries of the restore in the restored log name both jobs

### Requirement: Skip of the wait

When a restore request sets `force` and `skipJobWait`, the server SHALL cancel the active jobs one time and go on with no wait, and SHALL write an audit entry that names the person and the jobs. The server SHALL refuse `skipJobWait` without `force` with 400 `request.body-invalid`. The CLI help SHALL say that running tools are killed and that their last state can be lost.

#### Scenario: Skip
- **WHEN** a runner applies a change and an operator starts a restore with `--force --skip-job-wait`
- **THEN** the restore does not wait, `jobWait.skipped` is true, and the audit entry names the person and the job

#### Scenario: Skip without force
- **WHEN** a request sets `skipJobWait` and not `force`
- **THEN** the server answers 400 `request.body-invalid`, starts no restore, and writes a denial entry

### Requirement: A missing job page keeps a minimal durable record

A missing job page after a restore SHALL be acceptable only when a minimal durable record survives outside the replaced rows, holding the job, the attempt, the stable unit ID, the actor, the time, the last confirmed state and the result status. The server SHALL store the record under the fence before the swap for each job it cancels, waits for, leaves, or cannot map, and for each unresolved hold. When the record cannot be stored, the restore SHALL abort before the swap. The warning, the alert and the audit trail SHALL stay also when the unit is missing. An already accepted recovery artifact SHALL stay under its original authorization boundary: the restore SHALL NOT delete it, change it, install it, copy it or widen access to it.

#### Scenario: Absent job page
- **WHEN** a restore ends or holds a job whose row is absent from the restored data, and the minimal record is stored
- **THEN** the restore succeeds, the warning `job-page-missing`, the alert and the audit entry name the job and the stable unit ID, and a person reads the job, attempt, stable unit ID, actor, time, last confirmed state and result status from the record

#### Scenario: Absent unit
- **WHEN** the backup does not hold the unit of the absent job
- **THEN** the warning, the alert and the audit entry still exist and name the job and the stable unit ID

#### Scenario: Record cannot be stored
- **WHEN** the store cannot store the minimal record before the swap
- **THEN** the restore ends failed before the swap and the live data does not change

#### Scenario: Recovery artifact
- **WHEN** an accepted recovery artifact exists before the restore
- **THEN** the restore keeps it under its original authorization boundary and does not install or change it

### Requirement: Pre-swap signed writes are refused after the swap

After the swap the server SHALL refuse each pre-swap signed write, signed result, state write, lease renewal, claim renewal, lock request and upload of an attempt from before the swap, with a denial entry, also when the restored data holds no job row for the attempt. A verified late outcome SHALL be recorded as metadata, with the job, attempt, stable unit ID, actor, time, result status and whether the state was stored, without changing the restored job page, state or history. Forced continuation SHALL stay disabled until stale-write fencing passes on SQLite and PostgreSQL.

#### Scenario: Pre-swap signed write
- **WHEN** a runner sends a signed result or state write of a pre-swap attempt after the swap
- **THEN** the server refuses it with a denied audit entry, and the restored state and job page do not change

#### Scenario: Verified late outcome
- **WHEN** the server verifies a late signed outcome of a pre-swap attempt after the swap
- **THEN** the server records the job, attempt, stable unit ID, actor, time, result status and whether the state was stored as metadata, and the restored history does not change

#### Scenario: Forced continuation disabled
- **WHEN** stale-write fencing is not in place or has not passed on both stores
- **THEN** forced continuation is not enabled

#### Scenario: Recovery artifact boundary
- **WHEN** a late outcome refers to an accepted recovery artifact
- **THEN** the artifact keeps its original authorization boundary and the restored history does not change
