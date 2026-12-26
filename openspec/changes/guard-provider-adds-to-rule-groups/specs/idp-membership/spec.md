## ADDED Requirements

### Requirement: A rule that names a group stops the adds of the identity provider

When an approval rule, an approval default, a gate or an access limit names a group so that a new member can widen access, the server SHALL refuse each new membership from the identity provider in that group, unless the group is trusted from the identity provider or full sync is on. The server SHALL refuse the add when it cannot read these objects. The server SHALL keep each membership that exists.

#### Scenario: Approval rule names the group
- **WHEN** an approval rule names a group that is not trusted, and the claims of a sign-in name this group for a person who is not a member
- **THEN** the person signs in with no new membership, and one audit entry `group-claim:refuse-member` names the approval rule

#### Scenario: The rule comes after the mapping
- **WHEN** a person names a group in an approval rule after the identity provider added members to it
- **THEN** these members stay, and the next new member from the identity provider is refused

#### Scenario: Trusted group
- **WHEN** the group is trusted from the identity provider
- **THEN** the server adds the member, and the audit entry names the rule and the person who set the trust

#### Scenario: Full sync
- **WHEN** full sync is on and an approval rule names the group
- **THEN** the server adds the member

#### Scenario: The rules cannot be read
- **WHEN** the read of the rules fails during a sign-in
- **THEN** the server adds no membership and writes one audit entry that says so, and the person signs in

### Requirement: A claim removal that lifts a limit names it

When the group claims of a person no longer name a group, and the removal can lift an access limit or a gate, the server SHALL remove or suspend the membership and SHALL name the access limit or the gate in the audit entry.

#### Scenario: Access limit names the group
- **WHEN** a removal by a claim lifts an access limit that names the group
- **THEN** the membership ends, and the audit entry names the access limit

### Requirement: The trust of a group shows the rules that name it

When a person marks a group as trusted from the identity provider, the server SHALL answer with each approval rule, approval default, gate and access limit that names the group. The server SHALL give no ID and no scope of an object that the caller cannot read.

#### Scenario: Set the trust
- **WHEN** a site administrator sets the trust of a group that an approval rule names
- **THEN** the answer lists the approval rule with its ID and its scope

#### Scenario: Object that the caller cannot read
- **WHEN** the caller cannot read the gates of the namespace of a gate that names the group
- **THEN** the answer lists a gate with `readable` false and with no ID and no scope
