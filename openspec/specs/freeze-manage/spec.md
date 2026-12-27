# freeze-manage Specification

## Purpose

A change freeze stops the jobs that change units in a namespace for a period. This capability covers the routes that create, end and list the freezes of a namespace, the refusal of a job start and a phase dispatch that change a unit during an active freeze, the break-glass start, and the denial audit entry of each refusal. A plan job still runs during a freeze.

## Requirements

### Requirement: Create freeze

When a principal with the freeze manage action on the namespace creates a freeze on a namespace with no active freeze and a reason of 1 to 500 characters, the server SHALL store the freeze.

#### Scenario: Create freeze blocks job start
- **WHEN** a principal with the freeze manage action on the namespace creates a freeze on a namespace with no active freeze and a reason of 1 to 500 characters
- **THEN** the server stores the freeze with creator subject, reason, and time, and writes an audit entry that names the creator subject and the reason

#### Scenario: Create with long reason is refused
- **WHEN** a principal creates a freeze with a reason longer than 500 characters
- **THEN** the server answers 400 and stores no freeze

#### Scenario: Create on unknown namespace is refused
- **WHEN** a principal creates a freeze on a namespace that does not exist
- **THEN** the server answers 404 and stores no freeze

#### Scenario: Create without action is refused
- **WHEN** a principal without the freeze manage action on the namespace creates a freeze
- **THEN** the server answers 403 and stores no freeze

### Requirement: Refuse second create

While a namespace has an active freeze, the server SHALL refuse a second freeze create.

#### Scenario: Second create is refused
- **WHEN** a principal creates a freeze on a namespace with an active freeze
- **THEN** the server answers 409 and keeps the first freeze unchanged

### Requirement: End active freeze

When a principal with the freeze manage action on the namespace ends the active freeze of a namespace, the server SHALL mark the freeze ended.

#### Scenario: End freeze permits job start
- **WHEN** a principal with the freeze manage action on the namespace ends the active freeze
- **THEN** the server records the end with end time and actor subject, writes an audit entry for the end, and permits the next job start

#### Scenario: End without action is refused
- **WHEN** a principal without the freeze manage action on the namespace ends the active freeze
- **THEN** the server answers 403 and keeps the freeze active

### Requirement: Refuse end with none active

When a principal ends a freeze on a namespace with no active freeze, the server SHALL refuse the end.

#### Scenario: End with none active is refused
- **WHEN** a principal ends a freeze on a namespace with no active freeze
- **THEN** the server answers 404 and changes nothing

### Requirement: Refuse job start during freeze

While a namespace has an active freeze, the server SHALL refuse the start of a phase that changes resources, state or the code in git without the break-freeze action on the namespace. The server SHALL NOT refuse a plan start.

#### Scenario: Plan start during freeze runs
- **WHEN** a principal starts a plan job through the start route in a namespace with an active freeze
- **THEN** the server answers 201 and starts the job

#### Scenario: Start of a changing phase during freeze is refused
- **WHEN** a principal without the break-freeze action on the namespace starts a phase that changes a unit in a namespace with an active freeze
- **THEN** the store returns the frozen error, the server maps it to 409 with code job.frozen, and no phase starts

#### Scenario: Refusal in the store transaction has its entry in its own fenced write
- **WHEN** the store refuses a start or phase dispatch with the frozen error inside its transaction
- **THEN** the store transaction rolls back and the start stays refused
- **AND** the service writes one denial audit entry with the freeze ID and the refused action in its own fenced write after the refusal

#### Scenario: Refusal stands when its entry cannot be written
- **WHEN** the store refuses a start with the frozen error and the own fenced write of the denial entry fails
- **THEN** the start stays refused and the error says that the refusal has no record
- **AND** the route records the refusal through the shared denial limiter

#### Scenario: Running jobs keep running at freeze start
- **WHEN** a freeze starts while jobs are queued or running
- **THEN** the server keeps each queued and running job unchanged and refuses only each new start and phase dispatch

### Requirement: Refuse phase dispatch during a freeze

While a namespace has an active freeze, the server SHALL refuse each phase dispatch without the break-freeze action on the namespace.

#### Scenario: Cancel during a freeze succeeds
- **WHEN** a principal who may cancel a job cancels it in a namespace with an active freeze
- **THEN** the server cancels the job and does not answer job.frozen

### Requirement: Audit each dispatch refusal

The server SHALL write one denial audit entry for each refusal of a start by the freeze check. For a queued job, the server SHALL write one denial audit entry in each pass that refuses dispatch because of a freeze, and SHALL show the freeze in the job. The server SHALL keep the refusal if the entry write fails.

#### Scenario: Gate refusal before the transaction writes its own entry
- **WHEN** a gate before the store transaction refuses a dispatch because of an active freeze
- **THEN** the server writes one denial audit entry in its own fenced write right after the refusal, with the freeze ID, the refused action and the reason

#### Scenario: Failed entry write keeps the refusal
- **WHEN** a gate refuses a dispatch and the write of its denial entry fails
- **THEN** the server logs the write failure, keeps the dispatch refused and does not allow it

#### Scenario: Each fail-closed refusal writes an entry
- **WHEN** the freeze check returns an error other than the frozen error (no freeze store, a failed read of the active freeze, or a read that exceeds its bound) and refuses the dispatch
- **THEN** the server writes one denial audit entry that names the reason of that error

#### Scenario: Reconcile writes one entry for each freeze that holds a job
- **WHEN** a freeze first refuses dispatch of a queued job and the wait write succeeds
- **THEN** the server saves the wait and one denial in the same transaction
- **AND** the server writes no second denial for that job in that pass

#### Scenario: Reconcile writes one entry per refused job in each pass
- **WHEN** the reconcile loop refuses a queued job because of the same active freeze in two passes
- **THEN** the server writes one denial audit entry for that job in each pass
- **AND** the job shows the wait reason and the freeze ID without another update to the job in the second pass

#### Scenario: Another freeze writes another entry
- **WHEN** the freeze that holds a queued job ends, and another freeze holds the job in the next pass
- **THEN** the server writes one more denial audit entry, with the ID of the other freeze

#### Scenario: Job that cannot show the freeze
- **WHEN** the reconcile loop refuses a queued job because of an active freeze, and the write of the wait into the job fails or is not permitted
- **THEN** the server writes one denial audit entry in that pass, and tries the write of the wait again in the next pass

#### Scenario: Job that waits again after a new plan
- **WHEN** a job that showed a freeze runs a new plan phase and then waits again in the same freeze
- **THEN** the server writes one more denial audit entry for that job in each pass that refuses dispatch

#### Scenario: Another freeze with an ID that is not valid
- **WHEN** a queued job shows a freeze with an ID, and a freeze with an empty ID or an ID that is not valid refuses its dispatch
- **THEN** the server writes one denial audit entry in that pass

### Requirement: Permit break-glass start

When a principal with the break-freeze action on the namespace starts a job during an active freeze with breakFreezeReason of 1 to 500 characters, the server SHALL start the job.

#### Scenario: Break-glass start is recorded
- **WHEN** a principal with the break-freeze action on the namespace starts a job in a namespace with an active freeze with breakFreezeReason of 1 to 500 characters
- **THEN** the server starts the job and writes an audit entry that names the freeze, the starter subject, and the reason

#### Scenario: Break-glass start without reason is refused
- **WHEN** a principal with the break-freeze action on the namespace starts a job during an active freeze with an empty breakFreezeReason
- **THEN** the server answers 400 and starts no job

#### Scenario: Non-freeze start needs no reason
- **WHEN** a principal starts a job in a namespace with no active freeze with no breakFreezeReason
- **THEN** the server starts the job and ignores the missing reason

### Requirement: List freezes

When a principal with the namespace read action on the namespace lists the freezes of a namespace, the server SHALL return the active freeze and each ended freeze.

#### Scenario: List shows active and ended freezes
- **WHEN** a principal with the namespace read action on the namespace lists the freezes of a namespace
- **THEN** the server returns the active freeze and each ended freeze in time order with reason, creator subject, and times, with a page token and a limit

#### Scenario: Refused page token is audited
- **WHEN** a principal with the namespace read action on the namespace lists the freezes with a page token that the server refuses
- **THEN** the server answers 400 with error text that names `GET /api/dustpan/v1/namespaces/{namespace}/freezes`, returns no freeze, and writes a denial audit entry with the action `namespace:read`

#### Scenario: Frozen refusal text names the list route
- **WHEN** the server refuses a start with code job.frozen
- **THEN** the error text names `GET /api/dustpan/v1/namespaces/{namespace}/freezes` as the command that helps

#### Scenario: List without read is refused
- **WHEN** a principal without the namespace read action on the namespace lists the freezes
- **THEN** the server answers 404, the same answer as for an unknown namespace, and returns no freeze, so that the answer does not show whether the namespace exists

### Requirement: Break-freeze is an installation action
The server SHALL give the break-freeze action only through a grant on the installation, and the manage-freezes action through a grant on a namespace. A holder of one action SHALL NOT hold the other through it.

#### Scenario: Namespace grant does not give break-freeze
- **WHEN** a role with the break-freeze action is granted on a namespace and its holder starts a phase that changes a unit during an active freeze with breakFreezeReason
- **THEN** the server answers 409 with code job.frozen and starts no phase

#### Scenario: Manage-freezes without break-freeze
- **WHEN** a principal with the manage-freezes action and without the break-freeze action starts a job during an active freeze with breakFreezeReason
- **THEN** the server answers 409 with code job.frozen and starts no job, the same answer as in the scenario "Namespace grant does not give break-freeze"

#### Scenario: Break-freeze without manage-freezes
- **WHEN** a principal with the break-freeze action and without the manage-freezes action creates or ends a freeze
- **THEN** the server answers 403 and changes no freeze
