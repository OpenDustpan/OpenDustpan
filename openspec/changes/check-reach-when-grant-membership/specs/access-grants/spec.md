## ADDED Requirements

### Requirement: Token-right grant checks cover in its transaction

When a grant gives a role with principal:manage-tokens on a principal, the server SHALL check in the write transaction that the reach of the caller covers the reach of that principal, and SHALL store the approved reach with the grant.

#### Scenario: Non-covering grant refused
- **WHEN** the caller reach does not cover the target reach at the time of the write
- **THEN** the server answers 403, names the target and the missing actions, and stores no grant

#### Scenario: Covering group grant allowed
- **WHEN** the caller reach covers the target reach for a group grant
- **THEN** the server stores the grant with its approved reach

#### Scenario: Concurrent grant
- **WHEN** two grants run at the same time and one changes the reach that the other needs
- **THEN** the server refuses the grant that no longer has cover

#### Scenario: Access review shows approved reach
- **WHEN** a caller reads the access review of a principal
- **THEN** the review lists the approved reach of each grant
