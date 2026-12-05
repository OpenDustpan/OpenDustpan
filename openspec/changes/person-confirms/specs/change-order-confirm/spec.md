## ADDED Requirements

### Requirement: agent-cannot-confirm

When an agent requests the confirmation of a draft, the server SHALL refuse the request and SHALL write a denial entry that names the agent, the Dusty session and the approval ID.

#### Scenario: agent-confirm-in-a-session
- **WHEN** an agent principal requests a confirm in a Dusty session, also under an approval or a rule of the person
- **THEN** the server refuses it, changes nothing and writes one denial entry

#### Scenario: agent-confirm-with-its-own-token
- **WHEN** an agent principal requests a confirm with its own token
- **THEN** the server refuses it and writes one denial entry

### Requirement: session-person-is-the-author

When an agent drafted a change in a Dusty session, the server SHALL count the person of the session as the author for the approval rules, and a later end of the session or of the approval SHALL NOT change it.

#### Scenario: two-person-rule
- **WHEN** the namespace sets `authorMayApprove` false and the person of the Dusty session confirms and then approves
- **THEN** the second approval is refused with `access.denied` until a different eligible person approves

#### Scenario: one-person-installation
- **WHEN** the namespace sets `authorMayApprove` true and the person of the Dusty session confirms and then approves
- **THEN** the approval is accepted

#### Scenario: ended-session-keeps-the-author
- **WHEN** the Dusty session ended after the draft
- **THEN** the person of the session still counts as the author

### Requirement: confirmation-is-audited-before-apply

When a person confirms a draft, the server SHALL write the confirmation entry in the same transaction as the confirm, before any apply entry of that change.

#### Scenario: confirm-before-apply
- **WHEN** a person confirms a draft and an apply runs later
- **THEN** the audit log holds the confirmation entry before the first apply entry

### Requirement: fresh-step-follows-the-setting

When the installation setting `freshAuthEnabled` is on, the server SHALL refuse a confirm that has no fresh step, and an access token SHALL NOT give one. When the setting is off, the server SHALL ask for no step.

#### Scenario: access-token-with-the-setting-on
- **WHEN** a person confirms with an access token while `freshAuthEnabled` is on
- **THEN** the server answers 403 with `mfa.fresh-step-required`

#### Scenario: access-token-with-the-setting-off
- **WHEN** a person who holds the grant confirms with an access token while `freshAuthEnabled` is off
- **THEN** the server asks for no fresh step
