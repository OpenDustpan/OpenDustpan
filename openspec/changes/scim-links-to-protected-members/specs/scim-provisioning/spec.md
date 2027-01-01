## ADDED Requirements

### Requirement: A link to a person with protected rights waits for a confirmation

The server SHALL keep a link to a person with protected rights as pending until a person whose reach covers these rights confirms it. Until then, no SCIM write SHALL change the principal.

#### Scenario: Create for an administrator
- **WHEN** SCIM makes a user for a site administrator
- **THEN** the answer is 201, the connection lists the pending link, and the principal does not change

#### Scenario: Termination over a pending link
- **WHEN** SCIM terminates the person before the confirmation
- **THEN** the answer is 403 `scim.link-pending`, the termination is stored, and one critical notification exists

#### Scenario: Confirmation with a stored termination
- **WHEN** a person with enough reach confirms the link after that termination
- **THEN** the person is disabled in the same transaction

#### Scenario: Confirmation by a caller with less reach
- **WHEN** a person whose reach does not cover the person confirms the link
- **THEN** the answer is 403 `scim.reach-too-small`, and the audit log has a denied entry

#### Scenario: Link that changed
- **WHEN** the person joined another group after the caller read the list
- **THEN** the answer is 409 `scim.link-changed`, and nothing changes

#### Scenario: Termination after the caller read the list
- **WHEN** SCIM terminates the person after the caller read the list, and the caller confirms with `terminationWaits: false`
- **THEN** the answer is 409 `scim.link-changed`, and the person stays enabled

#### Scenario: Return before the confirmation
- **WHEN** a termination waits and SCIM sends `active: true`
- **THEN** the termination stays pending, the evidence remains and no right changes

#### Scenario: Refused link
- **WHEN** a person refuses the link, and SCIM sends the create again
- **THEN** the answer is 403 `scim.protected-person`

#### Scenario: Group with a pending user
- **WHEN** SCIM adds a pending user and another user to a mapped SCIM group
- **THEN** the request works, and only the other person joins the mapped group

#### Scenario: One changed link in a batch
- **WHEN** one of 100 links changed
- **THEN** the answer is 409, and no link is confirmed

### Requirement: Independent approval and escalation

The server SHALL refuse self-approval, recheck reach and identity at commit and retain unresolved terminations across restart and restore. It SHALL alert a responder immediately and escalate unanswered incidents. Creation of a pending resource SHALL NOT indicate successful deprovisioning.

#### Scenario: A pending person tries to approve the link
- **WHEN** the subject of the link tries to confirm it
- **THEN** the server refuses and audits the attempt without applying a grant

#### Scenario: No responder acknowledges the event
- **WHEN** a waiting termination passes the acknowledgement target of 15 minutes
- **THEN** the server escalates the incident to another responder even if duplicate alerts are suppressed
