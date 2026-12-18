## ADDED Requirements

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
