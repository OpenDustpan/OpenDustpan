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
