## ADDED Requirements

### Requirement: ended-approval-allows-nothing

When an approval, a session approval, an approval rule or a Dusty session has ended, the server SHALL not allow a later agent step through that object, SHALL check again at each step with no allow cache, and SHALL write one entry for each denial that names the agent, the session, the approval ID and the cause.

#### Scenario: step-after-end-with-live-session
- **WHEN** the agent sends a step that only an ended approval allowed, and the session of the person is live
- **THEN** the server asks the person again and does not run the step

#### Scenario: step-after-end-with-no-session
- **WHEN** the agent sends a step that only an ended approval allowed, and nobody can answer
- **THEN** the server answers 403 with the reason `approval-unavailable`, names the approval ID and the cause, and writes one denial entry

#### Scenario: replay-of-an-allow-answer
- **WHEN** the agent replays the bytes of an earlier allow answer after the end
- **THEN** the server does not allow the step

#### Scenario: store-error-fails-closed
- **WHEN** the store returns an error while the server reads an approval or a rule
- **THEN** the server does not allow the step, and during a database gap it answers 503 with `Retry-After: 5`

### Requirement: hours-approval-ends

An "allow for N hours" approval SHALL end at the grant time plus N hours, on revocation by the person or an administrator, and when an administrator disables the person, the agent Dusty or the namespace grant that the approval uses. Each end SHALL write one audit entry with the cause and the approval ID. A sign-out and the end of the Dusty session SHALL not end it.

#### Scenario: hours-approval-expires
- **WHEN** the grant time plus N hours passes
- **THEN** the approval allows no later step, and one entry with the cause `expired` and the approval ID exists

#### Scenario: hours-approval-revoked
- **WHEN** the person or an administrator revokes the approval
- **THEN** the approval allows no later step, and one entry with the cause `revoked` and the approval ID exists

#### Scenario: hours-approval-person-disabled
- **WHEN** an administrator disables the person who holds a live hours approval
- **THEN** the approval ends, allows no later step, and one entry with the cause `person-disabled` and the approval ID exists

#### Scenario: hours-approval-agent-disabled
- **WHEN** an administrator disables the agent Dusty while an hours approval is live
- **THEN** the approval ends, allows no later step, and one entry with the cause `agent-disabled` and the approval ID exists

#### Scenario: hours-approval-grant-disabled
- **WHEN** an administrator disables the namespace grant that a live hours approval uses
- **THEN** the approval ends, allows no later step, and one entry with the cause `grant-disabled` and the approval ID exists

#### Scenario: hours-approval-outlives-sign-out
- **WHEN** the person signs out, or the Dusty session of the grant ends, before the expiry
- **THEN** the hours approval stays live until its expiry or another end

### Requirement: allow-always-approval-ends

An "allow always" approval SHALL end when an administrator disables the person, disables the agent Dusty, or revokes the namespace grant that the approval uses. Each end SHALL write one audit entry with the cause and the approval ID.

#### Scenario: always-approval-person-disabled
- **WHEN** an administrator disables the person who holds a live "allow always" approval
- **THEN** the approval ends, allows no later step, and one entry with the cause `person-disabled` and the approval ID exists

#### Scenario: always-approval-agent-disabled
- **WHEN** an administrator disables the agent Dusty while an "allow always" approval is live
- **THEN** the approval ends, allows no later step, and one entry with the cause `agent-disabled` and the approval ID exists

#### Scenario: always-approval-grant-revoked
- **WHEN** an administrator revokes the namespace grant that a live "allow always" approval uses
- **THEN** the approval ends, allows no later step, and one entry with the cause `grant-revoked` and the approval ID exists

### Requirement: standing-objects-stop-with-approval-ended

When a standing approval ends, the server SHALL disable each standing object that it covers with the reason `approval-ended`, and SHALL start no job from it.

#### Scenario: trigger-and-schedule
- **WHEN** a run trigger, a drift schedule or a scheduled change has a standing approval that ended
- **THEN** the server disables it with the reason `approval-ended` and starts no job from it

#### Scenario: run-of-an-ended-session
- **WHEN** the Dusty session of a run ends
- **THEN** the run ends at its next step or before its next tool call with the stop reason `session-ended`, and the end entry names the cause of the session end

### Requirement: running-phase-follows-the-setting

When an approval or a session ends while a job has a running phase, the server SHALL apply the installation setting of revocation during an apply, and SHALL show its effective value in the API. The setting SHALL be an enum with the values `finish-confirmed` and `stop-now`, and its default SHALL be `finish-confirmed`.

#### Scenario: confirmed-phase-finishes
- **WHEN** the setting has the value `finish-confirmed` and a phase that the person confirmed is running
- **THEN** the phase finishes and no new phase starts

#### Scenario: unconfirmed-phase-stops
- **WHEN** the setting has the value `finish-confirmed` and a phase that the person did not confirm is running
- **THEN** the phase gets the refusal at its next call with the job token

#### Scenario: stop-now-stops-a-confirmed-phase
- **WHEN** the setting has the value `stop-now` and a phase that the person confirmed is running
- **THEN** the phase gets the refusal at its next call with the job token, and no new phase starts

#### Scenario: effective-value-in-the-api
- **WHEN** a person reads the setting and nobody set it
- **THEN** the answer shows the effective value `finish-confirmed` and that it comes from the default

#### Scenario: unknown-setting-value
- **WHEN** an administrator sends a value of the setting that is not `finish-confirmed` or `stop-now`
- **THEN** the server answers 400 `settings.value-invalid`, keeps the stored value and writes one failure entry, as the other setting routes do

### Requirement: finished-results-stand

When an approval or a session ends, the server SHALL keep each tool result and each change that finished before the end.

#### Scenario: finished-call-stands
- **WHEN** the agent finished a tool call before the end
- **THEN** the result stands and the server undoes nothing that a job applied

### Requirement: agent-cannot-end-an-approval

The server SHALL refuse a request of an agent to end an approval, an approval rule or a Dusty session, and SHALL write a denial entry.

#### Scenario: agent-end-refused
- **WHEN** an agent principal sends a request to end an approval, a rule or a session
- **THEN** the server refuses it, changes no row and writes one denial entry

### Requirement: end-takes-effect-at-once

When an approval, a rule or a Dusty session ends, the server SHALL disable each standing object of it and SHALL cancel its queued work in the same transaction as the end. A fenced sweep SHALL end each object whose end time passed, and the store SHALL refuse a sweep write with a stale fence.

#### Scenario: queued-work-canceled-in-the-end-transaction
- **WHEN** a person ends an approval that has a queued job and a run trigger
- **THEN** after the commit the job is canceled, the trigger is disabled with the reason `approval-ended`, and no claim picks up the job

#### Scenario: end-by-time
- **WHEN** the end time of an approval passes and the sweep runs
- **THEN** the sweep ends the approval, disables its standing objects, cancels its queued work and writes one end entry with the cause `expired`

#### Scenario: stale-sweep-fence
- **WHEN** a sweep writes with a fence that a newer lease replaced
- **THEN** the store refuses the write and no row changes

### Requirement: end-needs-no-fresh-sign-in

The server SHALL NOT ask for a fresh sign-in to end an approval, an approval rule or a Dusty session, with the fresh-authentication setting on or off.

#### Scenario: end-with-fresh-authentication-on
- **WHEN** `freshAuthEnabled` is on and the person ends an approval with no fresh step
- **THEN** the server ends the approval and writes one end entry

### Requirement: denial-disables-the-standing-object

When the server denies an agent step that a standing object started, it SHALL write one denial entry. It SHALL disable that object in the same transaction. The standing objects are a run trigger, a drift schedule and a scheduled change. The disable SHALL write its own audit entry that names the server as the actor, the object, the denial entry and the reason. The "why" answer of the disabled object SHALL name the denial entry.

#### Scenario: first-denial-disables-the-trigger
- **WHEN** the server denies a step that a run trigger started
- **THEN** the trigger is disabled with the reason of the denial, one denial entry and one disable entry exist, and the disable entry names the server, the trigger, the denial entry and the reason

#### Scenario: first-denial-disables-a-schedule-or-a-scheduled-change
- **WHEN** the server denies a step that a drift schedule or a scheduled change started
- **THEN** that object is disabled with the reason of the denial, and one denial entry and one disable entry exist for it

#### Scenario: why-names-the-denial-entry
- **WHEN** a person asks why a trigger is disabled, and a denial disabled it
- **THEN** the answer names the reason, the disable entry and the ID of the denial entry

#### Scenario: disabled-trigger-starts-nothing
- **WHEN** a trigger that a denial disabled reaches its next fire time
- **THEN** the server starts no job from it and writes no new denial entry

#### Scenario: disable-entry-write-fails
- **WHEN** the server cannot write the disable entry
- **THEN** the step stays refused, the trigger is not changed, and the next start of the trigger is checked again
