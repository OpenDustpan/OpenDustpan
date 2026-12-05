## ADDED Requirements

### Requirement: A run names a Dusty session

When a person starts a Dusty run, the server SHALL store the ID of one live Dusty session of that person with the run, and SHALL refuse a start that names no valid session.

#### Scenario: Start in a session
- **WHEN** a person in a console session, or with a personal access token of that person, starts a run and names a live Dusty session of that person
- **THEN** the run holds the session ID, the person and the credential ID.

#### Scenario: No session
- **WHEN** a person starts a run with no session ID
- **THEN** the start fails with the code agent.session-required and no run is written.

#### Scenario: Session that does not fit
- **WHEN** a person starts a run with a session that is unknown, ended or of another person
- **THEN** the start fails with the code agent.session-invalid and no run is written.

#### Scenario: Delegated token
- **WHEN** a client starts a Dusty session or a run with a delegated token
- **THEN** the start fails with 403 and the code access.denied, no session or run is written, and one denial entry is written.

#### Scenario: Break-glass session
- **WHEN** a client starts a run with a break-glass session
- **THEN** the start fails with 403 and the code access.denied, no run is written, and one denial entry is written.

### Requirement: The run ends with its session

While a run is active, the server SHALL resolve its Dusty session at the start of each step and before each tool call, and SHALL end the run when the session ended.

#### Scenario: End between steps
- **WHEN** the session ends after the model step and before the tools step
- **THEN** no tool call runs, the run ends with the stop reason session-ended, and the end entry names the cause of the session end.

#### Scenario: End while a call waits
- **WHEN** the session ends after a turn started and another instance takes the turn over
- **THEN** the next step resolves the session again and the run ends.

### Requirement: The check order allows a tool call

The server SHALL run a tool call of a Dusty run only when the check order of the never class, the ceiling, the deny rules, the ask rules, the allow rules and the autonomy level gives allow, and the grants of the person and of Dusty allow it.

#### Scenario: Allowed by an approval
- **WHEN** an approval or an allow rule of the person matches the call and the person has the grant
- **THEN** the call runs and its entry names the approval ID.

#### Scenario: Deny wins
- **WHEN** a deny rule and an allow rule both match the call
- **THEN** the call fails and the entry names the deny rule.

#### Scenario: Ask with a live session
- **WHEN** no object allows the call and the session is live
- **THEN** the server records an approval request, the run waits, and no tool runs until the person answers.

#### Scenario: Nobody can answer
- **WHEN** no object allows the call and no live session can answer
- **THEN** the call fails with the reason approval-unavailable and one entry is written.

#### Scenario: Destroy asks each time
- **WHEN** a session approval matches a call that destroys or replaces a stateful resource
- **THEN** the server asks the person again with the typed confirmation.

#### Scenario: Person has no grant
- **WHEN** an approval matches the call and the person has lost the grant
- **THEN** the call fails with the existing authorization error.

### Requirement: The audit entry names the session and the approval

Each tool call of a run SHALL write an entry whose agent block holds the session ID and the approval ID, and whose subject is the person.

#### Scenario: Entry of a call
- **WHEN** a run calls a read tool that the autonomy level allows
- **THEN** one entry exists with the person as subject, the session ID, the ID of the autonomy setting as the approval ID and the credential kind agent-run.

### Requirement: A stored run

The server SHALL keep each run in the store, with its session ID, and the store adapters SHALL pass the run store conformance suite.

#### Scenario: Restart
- **WHEN** an instance stops during a turn and another instance takes the turn over
- **THEN** the run continues from the last recorded step with the same session ID.

### Requirement: The reason of a call is checked first

The server SHALL check the reason of each tool call of a run with `audit.ValidateReason` before any other check and before any effect. When it refuses the reason, the server SHALL answer 400 with the code audit.reason-invalid, SHALL repeat no part of the reason, and SHALL write one denial entry whose reason is the fixed text "reason not valid" and that holds no part of the invalid value.

#### Scenario: Invalid reason
- **WHEN** a run calls a tool with a reason that holds a CR, an LF, U+2028, a bidirectional override, 501 code points or bytes that are not valid UTF-8
- **THEN** the call fails with 400 and the code audit.reason-invalid, no authorization check, approval check or effect runs, and one denial entry exists with the reason "reason not valid" and no part of the value.

### Requirement: No step without its entry

The server SHALL write the audit entry of an allowed tool call before its effect, SHALL run the effect only when that entry is written, and SHALL answer 503 with the code audit.entry-write-unavailable when the entry of an allowed or a denied call cannot be written.

#### Scenario: Entry of an allowed call fails
- **WHEN** the audit store cannot write the entry of an allowed call
- **THEN** the call has no effect and fails with 503 and the code audit.entry-write-unavailable.

#### Scenario: Denial entry fails
- **WHEN** the audit store cannot write the denial entry of a refused call
- **THEN** the call has no effect and fails with 503 and the code audit.entry-write-unavailable.

### Requirement: An outcome entry follows the effect

After the effect of an allowed tool call, the server SHALL write one outcome entry linked to the first entry by its step ID: done, or failed with the cause. When the outcome entry cannot be written, the server SHALL keep the effect and the first entry, and SHALL write one log line with the step ID.

#### Scenario: Outcome after the effect
- **WHEN** an allowed call runs its effect
- **THEN** one outcome entry exists, linked to the first entry of the step, with the outcome success or the outcome failure and the cause.

#### Scenario: Outcome entry fails
- **WHEN** the audit store cannot write the outcome entry after the effect
- **THEN** the effect stays, the first entry of the step still exists, and the server writes one log line with the step ID.
