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

No review rule, approval, apply or gate SHALL treat a change order in the state `draft` as a change order until a person confirms it.

#### Scenario: review-rule-ignores-a-draft
- **WHEN** a review rule matches the units of a `draft` change order
- **THEN** the server makes no review request for it

#### Scenario: approval-of-a-draft-is-refused
- **WHEN** a person sends an approval for a `draft` change order
- **THEN** the server refuses the approval, records no approval and writes one denial entry

#### Scenario: apply-of-a-draft-is-refused
- **WHEN** a client asks to apply a `draft` change order
- **THEN** the server refuses the apply, starts no job and writes one denial entry

#### Scenario: gate-ignores-a-draft
- **WHEN** a gate evaluates the change orders of a unit that has a `draft` change order
- **THEN** the gate does not evaluate the draft and records no gate result for it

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
