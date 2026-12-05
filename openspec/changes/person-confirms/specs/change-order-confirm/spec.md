## ADDED Requirements

### Requirement: agent-cannot-confirm

When an agent requests the confirmation of a draft, the server SHALL refuse the request with 403 `access.denied`. The server SHALL write a denial entry that names the agent, the Dusty session and the approval ID.

#### Scenario: agent-confirm-in-a-session
- **WHEN** an agent principal requests a confirm in a Dusty session, also under an approval or a rule of the person
- **THEN** the server answers 403 `access.denied`, changes nothing and writes one denial entry

#### Scenario: agent-confirm-with-its-own-token
- **WHEN** an agent principal requests a confirm with its own token
- **THEN** the server answers 403 `access.denied` and writes one denial entry

### Requirement: session-person-is-the-author

When an agent drafted a change in a Dusty session, the server SHALL count the person of the session as the author for the approval rules, and a later end of the session or of the approval SHALL NOT change it.

#### Scenario: two-person-rule
- **WHEN** the namespace sets `authorMayApprove` false and the person of the Dusty session confirms and then approves
- **THEN** the second approval is refused with `access.denied` until a different eligible person approves

#### Scenario: one-person-installation
- **WHEN** the namespace sets `authorMayApprove` true and the person of the Dusty session confirms and then approves
- **THEN** the approval is accepted

#### Scenario: other-confirmer-then-approves
- **WHEN** the namespace sets `authorMayApprove` false, a person who is not the author confirms the draft, and then that person approves
- **THEN** the behavior waits for the owner: the decisions do not say if the confirmer counts as an author for the approval rules, so no test fixes it yet

#### Scenario: ended-session-keeps-the-author
- **WHEN** the Dusty session ended after the draft
- **THEN** the person of the session still counts as the author

### Requirement: confirmation-is-audited-before-apply

When a person confirms a draft, the server SHALL write the confirmation entry in the same transaction as the confirm, before any apply entry of that change.

#### Scenario: confirm-before-apply
- **WHEN** a person confirms a draft and an apply runs later
- **THEN** `GET /api/audit/entries?objectID=<change order ID>` holds the confirmation entry before the first apply entry

#### Scenario: audit-write-fails
- **WHEN** the server cannot write the confirmation entry
- **THEN** the server answers 503 with the NEW code `audit.entry-write-unavailable`, and the change order stays in the state `draft`

#### Scenario: malformed-object-filter
- **WHEN** a caller reads `GET /api/audit/entries` with an `objectID` value that is not a valid ID, or with two `objectID` values
- **THEN** the server refuses the request and returns no entry

### Requirement: fresh-step-follows-the-setting

When the installation setting `freshAuthEnabled` is on, the server SHALL refuse a confirm that has no fresh step, and an access token SHALL NOT give one. When the setting is off, the server SHALL ask for no step.

#### Scenario: access-token-with-the-setting-on
- **WHEN** a person confirms with an access token while `freshAuthEnabled` is on
- **THEN** the server answers 403 with `mfa.fresh-step-required`

#### Scenario: access-token-with-the-setting-off
- **WHEN** a person who holds the grant confirms with an access token while `freshAuthEnabled` is off
- **THEN** the server asks for no fresh step

### Requirement: confirm-moves-the-draft

When a person confirms a change order in the state `draft`, the server SHALL require the action `changeorder:confirm` on the namespace. The server SHALL also require the reach of the person on each unit of the change order. The server SHALL move the change order out of the state `draft` in one transaction.

#### Scenario: person-confirms-a-draft
- **WHEN** a person with `changeorder:confirm` on the namespace and the reach on each unit confirms a change order in the state `draft`
- **THEN** the change order leaves the state `draft`, and one confirmation entry is written

#### Scenario: no-confirm-action
- **WHEN** a person without `changeorder:confirm` on the namespace confirms a draft
- **THEN** the server answers 403 `access.denied`, writes one denial entry, and the state stays `draft`

#### Scenario: no-reach-on-one-unit
- **WHEN** a person holds `changeorder:confirm` but has no reach on one unit of the draft
- **THEN** the server answers 403 `access.denied`, the denial entry names the unit, and the state stays `draft`

#### Scenario: not-a-draft
- **WHEN** a person confirms a change order that is not in the state `draft`
- **THEN** the server refuses the request and changes nothing

#### Scenario: draft-after-the-session-ended
- **WHEN** the Dusty session or the approval ended after the draft, and the person confirms the draft
- **THEN** the confirm succeeds, and the person of the session stays the author

### Requirement: confirm-and-approval-are-two-steps

The server SHALL NOT count a confirm as an approval. An approval SHALL be a separate act with its own audit entry.

#### Scenario: confirm-is-not-an-approval
- **WHEN** a person confirms a draft under an approval rule that needs one approval
- **THEN** the change order still waits for one approval, and the audit log holds one confirmation entry and no approval entry

#### Scenario: approval-has-its-own-entry
- **WHEN** an eligible person approves the confirmed change order
- **THEN** the audit log holds one approval entry that is separate from the confirmation entry
