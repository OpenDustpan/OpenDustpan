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
- **WHEN** the server cannot read the row of an active job and the request has no `force`
- **THEN** the restore ends failed and names the ID of the job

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

#### Scenario: Second start after a cancel
- **WHEN** an operator cancels a waiting restore and starts a second one with `force`
- **THEN** the jobs stay canceled, the server cancels them no second time, and the wait for each one ends at the bound from its first cancel

#### Scenario: Check only
- **WHEN** the restore is check-only
- **THEN** the server cancels no job and does not wait

### Requirement: Restore always goes on

A restore with `force` SHALL enter maintenance mode at the latest at the deadline, whatever the state of the jobs, and SHALL name each job that is left in a warning and in an audit entry.

#### Scenario: Lost runner
- **WHEN** the runner of a job is gone and the job stays `canceling` until the deadline
- **THEN** the restore goes on at the deadline, and the warning `jobs-left-running` and the audit entry name the job

#### Scenario: Unreadable row with force
- **WHEN** the only active job has a row that the server cannot read
- **THEN** the restore does not wait, and the warning `jobs-unreadable` and the audit entry name the row

#### Scenario: The list fails
- **WHEN** the list of the jobs fails while the database answers
- **THEN** the restore goes on with the warning `job-list-failed`

#### Scenario: Unusable deadline
- **WHEN** the stored deadline is later than the longest bound allows
- **THEN** the restore treats the wait as ended and goes on

### Requirement: No new change starts during the wait

While a restore with a stored wait is `checking` or `applying`, the server SHALL NOT dispatch a phase that changes resources, state or the code in git. The job SHALL stay `queued` with the wait reason `restore`.

#### Scenario: Start during the wait
- **WHEN** a person starts an apply phase during the wait
- **THEN** the job is `queued` with the wait reason `restore`, and no runner gets it

#### Scenario: Break-glass
- **WHEN** a job with a break-glass for a freeze reaches its apply phase during the wait
- **THEN** the phase does not dispatch

#### Scenario: Plan during the wait
- **WHEN** a person starts a plan during the wait
- **THEN** the plan phase dispatches

#### Scenario: The restore ends before the swap
- **WHEN** the restore fails or is canceled before the swap
- **THEN** the reconcile schedule dispatches the queued job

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
