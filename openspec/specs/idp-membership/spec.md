# idp-membership Specification

## Purpose
A group administrator can control which groups accept members from an identity provider. A refused addition leaves an audit entry and lets the person sign in without that membership. These rules cover group claims at sign-in.

## Requirements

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
- **WHEN** The audit write for a refused add fails.
- **THEN** The function returns an error and adds no membership.

#### Scenario: Audit failure on refused claim
- **WHEN** The audit write for a refused group claim at sign-in fails.
- **THEN** The sign-in fails with an error and the server adds no membership.

### Requirement: Claim refusal at sign-in

If the one function refuses an add from a group claim at sign-in, then the server SHALL sign the person in without that membership.

#### Scenario: Claim skipped
- **WHEN** A group claim names a protected group that refuses the add.
- **THEN** The person signs in with no new membership and one audit entry names the group and the rule.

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

### Requirement: The source of a membership from a sign-in

The server SHALL apply the group values of an LDAP sign-in with the membership source `ldap`, and the group values of each other sign-in method with the source `claim`. The server SHALL change no membership for a provider whose method kind has no source.

#### Scenario: LDAP sign-in
- **WHEN** a person signs in through an LDAP provider that returns groups
- **THEN** the memberships change with the source `ldap` and the provider ID, and the removals count with the kind `identity-provider` and the provider ID

#### Scenario: A kind with no source
- **WHEN** the group values of a provider with a local method kind reach the apply step
- **THEN** no membership changes and the sign-in fails

