## ADDED Requirements

### Requirement: Claim one slot once

When two instances claim a due trigger at the same time, the server SHALL store one delivery for the slot and start at most one plan job for it.

#### Scenario: Two instances race
- **WHEN** two instances call ClaimDue for the same trigger at the same time
- **THEN** one claim stores one pending delivery, and the other returns ErrNotDue and stores nothing

### Requirement: Catch up after outage

When the tick resumes after missed periods, the server SHALL start one plan job for the latest missed slot and none for an older slot, also when an older slot was claimed before the outage.

#### Scenario: Latest missed slot only
- **WHEN** the tick resumes after missed periods
- **THEN** one plan job starts for the latest missed slot and none for older slots, and the audit entry of the claim gives the number of skipped periods

#### Scenario: Older delivery pending after an outage
- **WHEN** the 10:00 delivery of an hourly trigger is pending and all servers stop until 15:30
- **THEN** the 10:00 delivery ends as superseded and one plan job starts, for the 15:00 slot, also when the worker tries the 10:00 delivery before the tick claims the newer slot

### Requirement: Refuse foreign slot

The server SHALL select a slot only from the stored next slot, the frequency and the clock of the store. If a stored slot is not a time of the frequency, then the server SHALL start no job for it.

#### Scenario: No caller gives a slot
- **WHEN** the tick claims a due trigger
- **THEN** the store selects the slot in the transaction of the claim, and the time of the tick has no effect on it

#### Scenario: Foreign slot in a delivery
- **WHEN** a pending delivery holds a slot that the frequency does not give
- **THEN** the server starts no job and ends the delivery with one audit entry

### Requirement: Refuse short frequency

If a frequency is below one hour or never runs, then the server SHALL refuse it at save.

#### Scenario: Short frequency refused
- **WHEN** a person saves a frequency below one hour or an expression that never runs
- **THEN** the save is refused with an error that names the one hour minimum

### Requirement: Record schedule source

When a schedule trigger starts a job, the server SHALL record the source kind schedule on the job.

#### Scenario: Source kind
- **WHEN** a schedule trigger starts a plan
- **THEN** the job shows the source kind schedule

### Requirement: Start as run-as principal

When a schedule trigger starts a plan, the server SHALL run the start as the run-as principal of the trigger.

#### Scenario: Scheduled plan principal
- **WHEN** a schedule trigger starts a plan
- **THEN** the job records the run-as principal of the trigger

#### Scenario: Last saver without access
- **WHEN** the last saver of the trigger is disabled or lost its grants, and the run-as principal has its grants
- **THEN** the plan starts

#### Scenario: Missing grant
- **WHEN** the stored grants of the run-as principal are revoked or missing when the server tries the start
- **THEN** no job starts, and one denied audit entry names the principal, the slot and the missing action

### Requirement: Claim without job

The server SHALL keep each claimed slot in a delivery until the delivery has an outcome. While an outage or a full limit of open jobs stops the delivery, the server SHALL try the same slot again until a newer slot is due or 24 hours passed. When a rule refuses the start, the server SHALL end the delivery as refused with one audit entry that names the slot and the cause.

#### Scenario: Crash after the claim
- **WHEN** the server stops after the claim and before the start
- **THEN** another try starts one plan job for the same slot

#### Scenario: Short outage
- **WHEN** a dependency fails during the first try and works during the second one
- **THEN** one plan job starts, and there is no denied audit entry

#### Scenario: Refused start
- **WHEN** the start is refused, for example because of a missing grant
- **THEN** the delivery ends as refused with one denied audit entry, and the server does not try that slot again

#### Scenario: Newer slot while a delivery waits
- **WHEN** a newer slot is claimed while an older delivery waits
- **THEN** the older delivery ends as superseded and names the newer slot

### Requirement: Advance next slot

When the server claims a slot, it SHALL move the stored next slot to the next time of the frequency in the same transaction. A start, a retry and a refusal SHALL NOT move it.

#### Scenario: Advance at the claim
- **WHEN** a slot is claimed
- **THEN** the next slot is the first time of the frequency after the claimed slot

#### Scenario: Failed claim
- **WHEN** the audit entry or the delivery of the claim cannot be written
- **THEN** the next slot does not move and no delivery is stored

### Requirement: Pause on repeated failure

When 5 slots in a row of a trigger end as refused, the server SHALL pause the trigger, SHALL write one audit entry and SHALL send one notification. An outage, a full job limit, and a superseded, canceled or expired delivery SHALL NOT count. A started delivery SHALL set the count to 0.

#### Scenario: Five refused slots pause
- **WHEN** the starts of 5 slots in a row are refused
- **THEN** the trigger pauses, sends one notification and claims nothing until a person resumes it, and the trigger shows the pause and its reason

#### Scenario: Outage does not pause
- **WHEN** a dependency fails for 5 slots in a row
- **THEN** the trigger does not pause

#### Scenario: Save does not resume
- **WHEN** a person saves a paused trigger
- **THEN** the trigger stays paused

#### Scenario: Resume
- **WHEN** a person with the settings action resumes the trigger
- **THEN** the count is 0, the next slot is the first one after the resume, no catch-up starts, and an audit entry names the person

### Requirement: First slot uses spread

When a person saves or enables a schedule trigger, the server SHALL set the first slot by the hash spread inside the period.

#### Scenario: First slot offset
- **WHEN** a person saves a schedule trigger
- **THEN** the next slot is the first frequency time at or after save plus the hash offset

### Requirement: Re-enabled trigger recomputes

When a person re-enables a disabled trigger, the server SHALL recompute the next slot from the enable time.

#### Scenario: Re-enable
- **WHEN** a person re-enables a disabled trigger
- **THEN** no catch-up starts for the disabled period

### Requirement: Tick idempotence

When a tick runs two times or late, the server SHALL store at most one delivery for a slot.

#### Scenario: Duplicate tick
- **WHEN** two ticks read the same due trigger
- **THEN** one claim succeeds and the other stores nothing

### Requirement: Save authorization

When a person saves a schedule trigger, the server SHALL check the settings action on the unit.

#### Scenario: Save check
- **WHEN** a person without the settings action saves a trigger
- **THEN** the save is refused

### Requirement: Stable unit reference

When a unit is renamed, the server SHALL keep the trigger on the stable unit ID.

#### Scenario: Renamed unit
- **WHEN** a unit is renamed
- **THEN** the trigger still starts plans for that unit

### Requirement: Scheduled write gate

When a scheduled job holds a phase that writes state, the server SHALL hold the job for approval under the built-in schedule gate.

#### Scenario: Write phase waits
- **WHEN** a scheduled job holds a phase that writes state
- **THEN** the job waits for approval

### Requirement: Save while a delivery waits

When a save changes the frequency, the run-as principal or enabled of a trigger, the server SHALL cancel its pending delivery with one audit entry and give the count in the answer. The server SHALL keep the delivery for any other save.

#### Scenario: Another frequency before the start
- **WHEN** a person saves another frequency after the claim and before the start
- **THEN** no job starts for the claimed slot, and an audit entry names the person and the canceled slot

#### Scenario: Save by another person
- **WHEN** another person saves the same frequency, run-as principal and enabled
- **THEN** the delivery stays pending and starts

#### Scenario: Save during a try
- **WHEN** a save that changes the frequency, the run-as principal or enabled commits after the checks of a try and before its commit
- **THEN** the server stores no job for the claimed slot

### Requirement: Refuse a schedule trigger without a runner pool

When a person saves a schedule trigger that is on, or enables one, in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL store no trigger change and set no slot. A save that leaves the trigger off SHALL need no runner pool.

#### Scenario: No runner pool refused
- **WHEN** a person saves a schedule trigger that is on, or enables one, in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `schedule-triggers`, and stores no trigger change and sets no slot.

#### Scenario: Turn off without a runner pool
- **WHEN** the last runner pool for jobs of the namespace was deleted and a person saves the schedule trigger as off
- **THEN** the server stores the trigger as off, clears its next slot and writes one audit entry.

### Requirement: Due slot without a runner pool

When a claimed slot is due and the namespace has no runner pool with the purpose `jobs`, the server SHALL end the delivery as refused, count the slot toward the pause after 5 refused slots and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace was deleted and a claimed slot is due
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the slot in it, and the slot counts toward the pause.

### Requirement: Restore starts no old slot

After the restore of a backup the server SHALL cancel each pending delivery and SHALL start at most one catch-up job for each trigger.

#### Scenario: Pending delivery in a backup
- **WHEN** a backup of Monday with a pending delivery is restored on Friday
- **THEN** no job starts for the slot of Monday, and an audit entry of the namespace holds the count of canceled deliveries

### Requirement: Record a slot that cannot be claimed

When a due slot already has a delivery, the server SHALL move the next slot, store no second delivery and write one audit entry. If the stored trigger is damaged, then the server SHALL pause it with one denied audit entry.

#### Scenario: Used slot
- **WHEN** the clock of the store moved back and a due slot already has a delivery
- **THEN** the next slot moves, no job starts, and one audit entry names the slot

#### Scenario: Wrong next slot
- **WHEN** the stored next slot is not a time of the frequency
- **THEN** the trigger pauses with one denied audit entry, and a resume computes a new next slot

#### Scenario: Row that does not validate
- **WHEN** the stored row of a due trigger does not validate
- **THEN** the trigger pauses with one denied audit entry that holds no value of the row, later ticks do not claim it, and a person can delete it
