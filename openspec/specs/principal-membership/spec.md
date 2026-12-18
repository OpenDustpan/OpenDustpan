# principal-membership Specification

## Purpose
A member add can give a principal a path to act as another principal, through a group that holds the right to manage tokens. The server checks, in the same write transaction as the member add, that the reach of the caller covers the reach of each target principal. A revoke that commits between the read and the write cannot make the member add pass. This spec does not define groups or sign-in.

## Requirements

### Requirement: Member add checks cover in its transaction

When a member add gives a principal an act-as path through a group that holds principal:manage-tokens, the server SHALL check in the write transaction that the reach of the caller covers the reach of each target principal.

#### Scenario: Non-covering add refused
- **WHEN** the caller reach does not cover a target of the group at the time of the write
- **THEN** the server answers 403 and adds no membership

#### Scenario: Covering add allowed
- **WHEN** the caller reach covers each target
- **THEN** the server adds the membership

#### Scenario: Concurrent add
- **WHEN** two adds run at the same time and one invalidates the cover of the other
- **THEN** the server refuses the add that no longer has cover

#### Scenario: Member add with no check
- **WHEN** a code path calls the store to add a member with no cover check
- **THEN** the store refuses the add and writes no membership and no audit entry

### Requirement: Claim add checks cover in its transaction

When a group claim of an identity provider adds a principal to a group, the server SHALL check in the write transaction of the claims that the reach of that principal covers the reach of each target of the delegation grants of the group, as a member add through the API does. A refusal or an error of the check SHALL refuse the add and write the audit entry `group-claim:refuse-member`.

#### Scenario: Non-covering claim add refused
- **WHEN** a sign-in claims a mapped group that holds `token-manager` on a service principal of a namespace, and the reach of the person does not cover the reach of that service
- **THEN** the server adds no membership and writes `group-claim:refuse-member` with the reason `the member does not cover the reach of the group`

#### Scenario: No cover check
- **WHEN** the applier of the group claims has no cover check
- **THEN** the server refuses each add with an audit entry

#### Scenario: Member of the group already
- **WHEN** the person is a member of the claimed group already
- **THEN** the server runs no cover check and keeps the membership
