# access-grants Specification

## Purpose
A grant that gives a role with the right to manage the tokens of a principal can let the holder act as that principal. The server checks, in the same write transaction as the grant, that the reach of the caller covers the reach of that principal. A revoke that commits between the read and the write cannot make the grant pass. A grant that makes a group protected gives the identity provider that manages the members the right to hand out the new rights. The server asks for a decision on the trust of the group in the same request. This spec does not define the roles or the grant model.

## Requirements

### Requirement: Token-right grant checks cover in its transaction

When a grant gives a role with principal:manage-tokens on a principal, the server SHALL check in the write transaction that the reach of the caller covers the reach of that principal.

#### Scenario: Non-covering grant refused
- **WHEN** the caller reach does not cover the target reach at the time of the write
- **THEN** the server answers 403, names the target and the missing actions, and stores no grant

#### Scenario: Covering group grant allowed
- **WHEN** the caller reach covers the target reach for a group grant
- **THEN** the server stores the grant

#### Scenario: Concurrent grant
- **WHEN** two grants run at the same time and one changes the reach that the other needs
- **THEN** the server refuses the grant that no longer has cover

### Requirement: Protecting grant needs a trust decision

The server SHALL refuse a grant to a group on the installation or on a principal of it when the group is protected after the grant, the request holds no decision on the trust of the group, and one of these is true: the group was not protected before and has a current membership that an identity provider manages, or the group is trusted from the identity provider. The server SHALL check this in the write transaction, SHALL store nothing on a refusal, and SHALL write the refusal to the audit log.

#### Scenario: No decision
- **WHEN** a protecting grant lacks a trust decision and the group has a member from the identity provider, active or suspended
- **THEN** the server answers 400 with `access.trust-decision-required` and stores no grant

#### Scenario: No decision for a trusted group
- **WHEN** a grant to a trusted group lacks a trust decision and the group is protected after the grant
- **THEN** the server answers 400 with `access.trust-decision-required` and stores no grant

#### Scenario: Grant in a namespace
- **WHEN** a grant in a namespace to a trusted group that is protected lacks a trust decision
- **THEN** the server stores the grant

#### Scenario: Member added during the request
- **WHEN** the identity provider adds the first member after the request started and before the grant is stored
- **THEN** the server refuses the grant

#### Scenario: Decision given
- **WHEN** the same request sets the trust decision
- **THEN** the server stores the grant and the decision together, writes one audit entry for each, and keeps the members of the group

### Requirement: A trust decision in a grant needs the rights of a trust change

The server SHALL ask for a fresh step for each trust decision in a grant. For a decision that changes the trust, the server SHALL also check in the write transaction that the caller holds `server:manage-sign-in` on the installation and a reach that covers the group with the new grant. The server SHALL refuse a decision in a grant to a principal or in a namespace.

#### Scenario: Caller without the rights
- **WHEN** a caller who may grant the role but does not hold `server:manage-sign-in` sends the decision `true`
- **THEN** the server refuses the request, stores no grant and keeps the trust, and writes a denied audit entry with the action `server:manage-sign-in`

#### Scenario: Decision that no write can apply
- **WHEN** a grant to a principal or in a namespace holds a trust decision
- **THEN** the server answers 400 and stores no grant
