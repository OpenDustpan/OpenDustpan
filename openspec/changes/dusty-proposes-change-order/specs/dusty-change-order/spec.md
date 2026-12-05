## ADDED Requirements

### Requirement: dusty-writes-a-draft-in-a-session

When Dusty acts in a live Dusty session and the check order allows the draft write for the unit, the server SHALL store a draft that names the person, the agent, the session and the approval ID, and SHALL NOT treat the draft as a change order.

#### Scenario: draft-in-a-live-session
- **WHEN** Dusty writes a draft for a unit and an approval of the person allows it
- **THEN** the draft names the person, the agent, the session and the approval ID, and no change order exists

### Requirement: a-refused-check-refuses-the-draft

If the session has ended, or the check order does not give allow for the unit, then the server SHALL refuse the draft and SHALL store nothing.

#### Scenario: ended-session
- **WHEN** Dusty drafts after the session ended and nobody can answer
- **THEN** the server refuses the draft with `approval-unavailable` and stores nothing

#### Scenario: unit-denied
- **WHEN** Dusty drafts for a unit that a deny rule or the ceiling refuses
- **THEN** the server refuses the draft and stores nothing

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
