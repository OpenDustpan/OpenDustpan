## ADDED Requirements

### Requirement: dusty-writes-a-draft-in-a-session

When Dusty acts in a live Dusty session and the check order allows the draft write for the unit, the server SHALL store a change order in the state `draft`. The change order SHALL name the person, the agent, the session and the approval ID.

#### Scenario: draft-in-a-live-session
- **WHEN** Dusty writes a draft for a unit and an approval of the person allows it
- **THEN** a change order in the state `draft` exists, and it names the person, the agent, the session and the approval ID

### Requirement: a-refused-check-refuses-the-draft

If the session has ended, or the check order does not give allow for the unit, then the server SHALL refuse the draft and SHALL store nothing.

#### Scenario: ended-session
- **WHEN** Dusty drafts after the session ended and nobody can answer
- **THEN** the server refuses the draft with `approval-unavailable` and stores nothing

#### Scenario: unit-denied
- **WHEN** Dusty drafts for a unit that a deny rule or the ceiling refuses
- **THEN** the server answers 403 with `access.denied`, stores nothing and writes one denial entry

#### Scenario: no-reach-on-one-unit
- **WHEN** Dusty drafts for two units and the person has no reach on one of them
- **THEN** the server answers 403 with `access.denied`, stores nothing and writes one denial entry

#### Scenario: audit-write-fails
- **WHEN** the server cannot write the audit entry of the draft
- **THEN** the server answers 503 with the NEW code `audit.entry-write-unavailable` and stores nothing

### Requirement: draft-once-for-one-key

When Dusty repeats a draft write with the same run, turn and call index key, the server SHALL return the first draft and SHALL NOT store a second draft.

#### Scenario: repeat-with-the-same-key
- **WHEN** Dusty repeats a draft write with the same key
- **THEN** the server answers the first draft and stores no second draft

### Requirement: draft-records-no-approval

The server SHALL NOT record an approval from a draft or from an agent.

#### Scenario: no-approval
- **WHEN** Dusty writes a draft
- **THEN** the draft holds no approval

### Requirement: a-draft-is-not-acted-on-before-the-confirm

Until a person confirms it, no reader SHALL treat a change order in the state `draft` as a change order. The readers are the review rules, approvals, verdicts, signatures, plan jobs, apply jobs, job requests, gates, merge queue, schedules, open-change-order limit and dependency order.

#### Scenario: review-rule-ignores-a-draft
- **WHEN** a review rule matches the units of a `draft` change order
- **THEN** the server makes no review request for it

#### Scenario: approval-of-a-draft-is-refused
- **WHEN** a person sends an approval for a `draft` change order
- **THEN** the server answers 403 `access.denied`, records no approval and writes one denial entry

#### Scenario: verdict-on-a-draft-is-refused
- **WHEN** a person sends a verdict on a `draft` change order
- **THEN** the server answers 403 `access.denied`, records no verdict and writes one denial entry

#### Scenario: signature-on-a-draft-is-refused
- **WHEN** a person sends a signature on a `draft` change order
- **THEN** the server answers 403 `access.denied`, records no signature and writes one denial entry

#### Scenario: plan-job-of-a-draft-is-refused
- **WHEN** a client asks for a plan job of a `draft` change order
- **THEN** the server answers 403 `access.denied`, starts no job and writes one denial entry

#### Scenario: apply-of-a-draft-is-refused
- **WHEN** a client asks to apply a `draft` change order
- **THEN** the server answers 403 `access.denied`, starts no job and writes one denial entry

#### Scenario: job-request-for-a-draft-is-refused
- **WHEN** a job request names a `draft` change order
- **THEN** the server answers 403 `access.denied`, queues no job and writes one denial entry

#### Scenario: gate-ignores-a-draft
- **WHEN** a gate evaluates the change orders of a unit that has a `draft` change order
- **THEN** the gate does not evaluate the draft, does not count it and records no gate result for it

#### Scenario: merge-queue-refuses-a-draft
- **WHEN** a client asks to put a `draft` change order in the merge queue
- **THEN** the server answers 403 `access.denied`, adds no queue entry and writes one denial entry

#### Scenario: schedule-refuses-a-draft
- **WHEN** a client asks to schedule a `draft` change order
- **THEN** the server answers 403 `access.denied`, stores no schedule and writes one denial entry

#### Scenario: open-change-order-limit-ignores-a-draft
- **WHEN** a namespace has a limit of open change orders and holds a `draft` change order
- **THEN** the limit does not count the draft

#### Scenario: dependency-order-ignores-a-draft
- **WHEN** the server computes the dependency order of the change orders of a namespace that holds a `draft` change order
- **THEN** the order does not hold the draft

### Requirement: a-by-id-path-refuses-a-draft

A by-ID path that is not a draft route and loads a change order in the state `draft` SHALL refuse with 403 `access.denied` and write one denial entry. The draft routes are the draft write, the read, the list and the confirm. The port adapter, the service and the HTTP handler SHALL each refuse the draft, and each SHALL stop it alone.

#### Scenario: port-adapter-refuses-a-draft
- **WHEN** a caller loads a `draft` change order by ID through the port adapter for a path that is not a draft route
- **THEN** the adapter returns the refusal and no change order

#### Scenario: port-adapter-refuses-an-unknown-path-class
- **WHEN** a caller loads a change order by ID through the port adapter with a zero or an unknown path class
- **THEN** the adapter returns the refusal and no change order

#### Scenario: no-read-gets-the-existing-denial
- **WHEN** a caller with no read on a `draft` change order calls a by-ID path that is not a draft route
- **THEN** the authorization check runs first, and the caller gets the existing denial (404 or 403), not the draft refusal

#### Scenario: service-refuses-a-draft
- **WHEN** the service gets a `draft` change order for a path that is not a draft route, and the adapter returned it
- **THEN** the service refuses it with `access.denied`, changes nothing and writes one denial entry

#### Scenario: handler-refuses-a-draft
- **WHEN** the HTTP handler of a path that is not a draft route gets a `draft` change order, and the service returned it
- **THEN** the handler answers 403 `access.denied`, changes nothing and writes one denial entry

### Requirement: list-and-read-show-the-state

The list and read routes of change orders SHALL return the state of each change order, `draft` included.

#### Scenario: read-a-draft
- **WHEN** a person reads a `draft` change order
- **THEN** the answer holds the state `draft`

#### Scenario: list-with-a-draft
- **WHEN** a person lists the change orders of a namespace that holds a draft and a confirmed change order
- **THEN** each item holds its state, and the draft shows `draft`

### Requirement: a-draft-outlives-its-session

The end of a Dusty session or of an approval SHALL NOT change a `draft` change order, and the person SHALL be able to confirm it after the end.

#### Scenario: session-ends-before-the-confirm
- **WHEN** the Dusty session of a draft ends before the confirm
- **THEN** the draft keeps the state `draft`, and the person may confirm it
