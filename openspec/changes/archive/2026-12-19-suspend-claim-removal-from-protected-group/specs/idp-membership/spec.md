## ADDED Requirements

### Requirement: A claim removal from a protected group suspends the membership

When the group claims of a person no longer name a protected group, the server SHALL suspend the membership of that source and source ID and SHALL NOT end it. The server SHALL treat a group whose protection it cannot check as protected. The server SHALL NOT end or activate a suspended membership from a group claim.

#### Scenario: Protected group
- **WHEN** the claims of a sign-in no longer name a protected group of the person
- **THEN** the membership has the state `suspended`, the person loses the rights of the group, the result lists the group in `Suspended`, and one audit entry `group-claim:suspend-member` names the group

#### Scenario: Check fails
- **WHEN** the protected check fails or gives no answer for the group
- **THEN** the membership is suspended and not ended

#### Scenario: Named again
- **WHEN** a later sign-in names the group again or still does not name it
- **THEN** the membership stays suspended and no audit entry is written
