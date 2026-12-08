## ADDED Requirements

### Requirement: One membership function

When the identity provider adds a member to a group, the server SHALL apply the change only through the one function ApplyGroupClaims, which records the source and refuses closed groups and protected groups.

#### Scenario: Refused protected add
- **WHEN** The identity provider adds a member to a protected group.
- **THEN** The server lists the group in Refused, adds no membership and writes one audit entry that names the protected-group rule.

#### Scenario: Refused closed add
- **WHEN** The identity provider adds a member to a group that a person closed with the switch.
- **THEN** The server lists the group in Refused, adds no membership and writes one audit entry that names the closed switch.

#### Scenario: Protected check fails
- **WHEN** The check of the protected state of the group returns an error.
- **THEN** The server treats the group as protected, refuses the add and adds no membership.

#### Scenario: Open add
- **WHEN** The identity provider adds a member to a group that is not closed and not protected.
- **THEN** The server adds the membership with its source and writes one audit entry.

#### Scenario: Repeat add keeps source
- **WHEN** An add meets a local membership or a present membership of the same source.
- **THEN** The local source stays and one audit entry names both sources; a same-source repeat changes no row.

### Requirement: One transaction with audit

When the one function checks and writes memberships, the server SHALL do the check and the membership plus audit writes in one transaction.

#### Scenario: Audit failure on refused add
- **WHEN** The audit write for a refused SCIM add fails.
- **THEN** The server answers 500 and adds no membership.

#### Scenario: Audit failure on refused claim
- **WHEN** The audit write for a refused claim fails.
- **THEN** The server blocks the sign-in with 500 and adds no membership.

### Requirement: SCIM and claim mapping

If the one function refuses an add, then the server SHALL map a SCIM call to a SCIM error and a group claim to a sign-in without that membership.

#### Scenario: SCIM error
- **WHEN** The function refuses a SCIM add.
- **THEN** The server answers a SCIM error with code access.denied that names the group and the rule.

#### Scenario: Claim skipped
- **WHEN** A group claim names a protected group that refuses the add.
- **THEN** The person signs in with no new membership and one audit entry names the group and the rule.

### Requirement: Atomic SCIM patch

If one operation of a SCIM PATCH request is refused, then the server SHALL refuse the whole request and commit no operation.

#### Scenario: Atomic SCIM patch
- **WHEN** One operation of a SCIM PATCH is refused and another is accepted.
- **THEN** The server refuses the whole request and commits no row.

### Requirement: Bulk status per operation

When a SCIM Bulk request holds several operations, the server SHALL answer a status for each operation.

#### Scenario: Mixed bulk
- **WHEN** One operation of a SCIM Bulk request is refused and another is accepted.
- **THEN** The server commits the accepted operation, and the answer gives the refusal status for the refused operation and the success status for the other.
