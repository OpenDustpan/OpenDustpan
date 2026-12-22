## ADDED Requirements

### Requirement: A job that changes a unit stops an enter without force

While a job is `dispatched`, `running` or `canceling` in a phase that changes resources, state or the code in git, the server SHALL refuse to enter maintenance mode without `force`, and SHALL name the ID and the unit of each such job.

#### Scenario: Apply phase
- **WHEN** a job runs its apply phase and an operator starts a restore without `force`
- **THEN** the restore ends failed with the code `maintenance.active-work`, names the job, and no live data changes

#### Scenario: Deliver phase
- **WHEN** a write-back job runs its deliver phase and an operator starts a restore without `force`
- **THEN** the restore ends failed and names the job

#### Scenario: Plan phase
- **WHEN** the only active job runs its plan phase
- **THEN** the job does not stop the enter

#### Scenario: Unreadable row
- **WHEN** the row of a job in an apply phase does not decode and the request has no `force`
- **THEN** the restore ends failed and names the ID and the unit of the job

#### Scenario: Unreadable row in a plan phase
- **WHEN** the row of a job in a plan phase does not decode
- **THEN** the row does not stop the enter

#### Scenario: Change of the audit chain
- **WHEN** a person approves a change of the audit chain while a job runs its apply phase
- **THEN** the server refuses the approval, names the job and stays in normal mode

### Requirement: The maintenance route cancels no job

`POST /maintenance/enter` SHALL refuse while a job is active in a phase that changes a unit, also with `force`, and SHALL NOT cancel the job.

#### Scenario: Forced enter with a job and an update
- **WHEN** a job runs its apply phase, a user runs an update, and an operator sends a forced enter
- **THEN** the server answers 409, names the job, cancels neither the job nor the update, and releases no lock

### Requirement: Bounded wait

When a restore with `force` finds active jobs, the server SHALL cancel each one in the normal way before it enters maintenance mode, and SHALL wait for them until one stored deadline: the start of the wait plus the longest grace in use plus the report time.

#### Scenario: The tool saves its state
- **WHEN** a runner applies a change and the tool ends inside its grace
- **THEN** the server records the end of the job and its last state before it enters maintenance mode

#### Scenario: Dispatched job
- **WHEN** no runner has claimed the job
- **THEN** the cancel ends the job at once and the restore does not wait for it

#### Scenario: Takeover
- **WHEN** another instance takes over the restore during the wait
- **THEN** the deadline does not change

#### Scenario: Cancel of the restore
- **WHEN** an operator cancels the restore during the wait
- **THEN** the wait ends, the live data does not change, and the server stays in normal mode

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

### Requirement: Lock of a job with no result after the swap

When the live data holds the workspace lock of a job whose phase changes the unit, the server SHALL set a new lock on the restored workspace in the transaction of the swap. The lock SHALL name the restore and the job. Only a force-unlock with `unit:write-forced` SHALL release it. The restore SHALL name in a warning each workspace that has this lock, and each stack and workspace that cannot have it.

#### Scenario: Workspace in the backup
- **WHEN** a job holds the lock of a workspace at the deadline, and the backup holds the workspace with no lock
- **THEN** the restored workspace is locked, its reason names the restore and the job, and the warning `job-locks-kept` names the workspace

#### Scenario: Apply after the restore
- **WHEN** a person runs `tofu apply` on this workspace after the restore
- **THEN** the server refuses the lock and shows the reason

#### Scenario: Old tool
- **WHEN** the tool of the job writes state or unlocks with its old lock ID after the restore
- **THEN** the server refuses it, and the workspace stays locked

#### Scenario: Release
- **WHEN** a person with `unit:write` only unlocks the workspace, and then a person with `unit:write-forced` force-unlocks it
- **THEN** the first request is refused with a denial entry, and the second one releases the lock with an audit entry

#### Scenario: Second restore
- **WHEN** a second restore with `force` runs before a person released the lock
- **THEN** the workspace is locked after it, and the reason names the job

#### Scenario: Workspace that is not in the backup
- **WHEN** the backup does not hold the workspace
- **THEN** the server sets no lock, and the warning `job-locks-lost` names the workspace and the job

#### Scenario: Pulumi stack
- **WHEN** a Pulumi update of a job still ran at the deadline
- **THEN** the server sets no lock on the restored stack, and the warning `job-locks-lost` and an audit entry name the stack and the job

#### Scenario: Plan lock
- **WHEN** a job in its plan phase holds the lock of a workspace at the swap
- **THEN** the restored workspace is not locked

### Requirement: Restore does not wait longer than its deadline

A restore with `force` SHALL NOT wait for a job after the deadline, whatever the state of the jobs, and SHALL name each job that is left in a warning and in an audit entry. A restore that a database error ends before maintenance mode SHALL change no live data.

#### Scenario: Lost runner
- **WHEN** the runner of a job is gone and the job stays `canceling` until the deadline
- **THEN** the restore goes on at the deadline, and the warning `jobs-left-running` and the audit entry name the job

#### Scenario: Unreadable row with force
- **WHEN** the only active job has a row that the server cannot read
- **THEN** the server tries one time to cancel the job, the restore does not wait, and a row that stays is in the warning `jobs-unreadable` with its unit

#### Scenario: Failed cancel
- **WHEN** each cancel of a job fails while the database answers
- **THEN** the restore goes on at the deadline, and the warning `jobs-not-canceled` and the audit entry name the job

#### Scenario: More errors than the attempts of a step
- **WHEN** the list of the jobs or a cancel fails 6 times while the database answers
- **THEN** the restore does not end failed for that reason

#### Scenario: Database down
- **WHEN** the database does not answer for all attempts of the step
- **THEN** the restore ends failed, and no live data and no failover version changed

#### Scenario: The list fails
- **WHEN** the list of the jobs fails while the database answers
- **THEN** the restore goes on with the warning `job-list-failed`

#### Scenario: Unusable deadline
- **WHEN** the stored deadline is in the year 9999
- **THEN** the restore treats the wait as ended and goes on

### Requirement: No new change dispatches during the wait

A restore with `force` that is not check-only SHALL store its wait before its first list of the jobs, also when no job is active. While that restore is `checking` or `applying`, the server SHALL NOT dispatch a phase that changes resources, state or the code in git, and SHALL NOT dispatch any phase of an OpenTofu job. The job SHALL stay `queued` with the wait reason `restore`.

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

While a restore with a stored wait is `checking` or `applying`, the server SHALL refuse the start of an update that changes a stack and a new lock of a workspace, and SHALL name the restore as the reason. An update or a run that already started SHALL be able to save its state and to end.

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

While a restore waits for jobs, the server SHALL answer the start and the end of the wait and the jobs in the restore resource, and `opendustpan restore` SHALL print them.

#### Scenario: Read during the wait
- **WHEN** an operator reads the restore during the wait
- **THEN** `jobWait` holds `until`, `waiting` true and each job with its unit

#### Scenario: Many jobs
- **WHEN** the restore waits for 101 jobs
- **THEN** `jobs` holds 100 jobs and `moreJobs` is 1

#### Scenario: CLI
- **WHEN** the list of the jobs changes during the wait
- **THEN** the command prints one line with the count, the end of the wait and the jobs

### Requirement: Each cancel has a record

When a forced restore cancels a job, the server SHALL write an audit entry that names the job, the restore and the person who asked for it. After the swap, the audit log SHALL name the canceled jobs and the jobs that were left.

#### Scenario: After the swap
- **WHEN** a forced restore canceled one job and left another one, and the swap replaced the audit log
- **THEN** the entries of the restore in the restored log name both jobs

### Requirement: Skip of the wait

When a restore request sets `force` and `skipJobWait`, the server SHALL cancel the active jobs one time and go on with no wait, and SHALL write an audit entry that names the person and the jobs.

#### Scenario: Skip
- **WHEN** a runner applies a change and an operator starts a restore with `--force --skip-job-wait`
- **THEN** the restore does not wait, `jobWait.skipped` is true, and the audit entry names the job

#### Scenario: Skip without force
- **WHEN** a request sets `skipJobWait` and not `force`
- **THEN** the server answers 400 `request.body-invalid`, starts no restore, and writes a denial entry
