## ADDED Requirements

### Requirement: A job gives a notification for each state that a person acts on

When a job enters the state running, awaiting-approval or a terminal state, the server SHALL append one notification of the type of that state in the scope of the namespace of the job. The append SHALL be in the transaction of the change. A state that no person acts on SHALL give none.

#### Scenario: A job starts and ends
- **WHEN** a runner claims a job and the job succeeds
- **THEN** the outbox holds one `job.started` and one `job.succeeded`, and each names the job and the stable ID of the workspace or stack

#### Scenario: A job waits for approval
- **WHEN** a job enters awaiting-approval, at its create or later
- **THEN** the outbox holds one `job.awaiting-approval` with the severity `warning`

#### Scenario: A default approval is added to a queued job
- **WHEN** the server adds the default approval of a namespace to a queued job
- **THEN** the outbox holds one `job.awaiting-approval`

#### Scenario: Each other end
- **WHEN** a job fails, is canceled, is rejected, expires or is blocked
- **THEN** the outbox holds one notification of the type of that state

#### Scenario: A final state version closes a job
- **WHEN** the final state version of a unit closes a job that awaits it
- **THEN** the outbox holds one `job.succeeded` with the subject `@server`

#### Scenario: The change rolls back
- **WHEN** the change of a job fails, for example on a stale fence or a failed audit append
- **THEN** the outbox holds no notification of the change

#### Scenario: The append fails
- **WHEN** the outbox refuses the append
- **THEN** the change of the job fails and the job keeps its state

### Requirement: A job gives one start and one notification for each wait

The server SHALL keep at most one `job.started` and one terminal notification for each job. It SHALL append a new `job.awaiting-approval` for each time that the job starts to wait.

#### Scenario: Another runner takes over
- **WHEN** a second runner claims a job that already ran
- **THEN** the outbox holds no second `job.started`

#### Scenario: A job waits a second time
- **WHEN** a job that was approved needs approval again
- **THEN** the outbox holds a second `job.awaiting-approval`

### Requirement: A job notification holds no text of a tool

A notification of a job SHALL hold names, IDs, the operation, the purpose and the state only. It SHALL NOT hold the reason of the state, a log, a plan or a secret value.

#### Scenario: The reason holds a secret
- **WHEN** a job fails with a reason that holds a secret
- **THEN** no field of the notification and no webhook body holds the reason

### Requirement: Access to a job notification follows the stable ID of its unit

Before each send, the server SHALL check that the creator of the subscription can read the unit with the stable ID in the notification. It SHALL NOT use the name of the unit for this check, and it SHALL refuse a notification of a unit with no stable ID.

#### Scenario: Another unit has the name now
- **WHEN** a workspace is deleted, a new one gets its name, and a job of the old one ends
- **THEN** a creator who can read only the new workspace gets no notification of the job
