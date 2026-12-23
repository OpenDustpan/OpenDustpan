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
