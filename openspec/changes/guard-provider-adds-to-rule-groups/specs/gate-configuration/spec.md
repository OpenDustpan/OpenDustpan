## ADDED Requirements

### Requirement: A policy save refuses an untrusted provider-managed group

When a person saves an approval rule, an approval default, a gate or an access limit that names a group, the server SHALL check the group before the object is stored or active. A group is provider-managed when its source is a directory, a group mapping names it, or a current membership has the source `claim`, `ldap` or `scim`. When the group is provider-managed, is not trusted from the identity provider and full sync is off, the server SHALL refuse the save with status 409 and the code `gate.group-untrusted`. The refusal SHALL name the group and the action `server:manage-sign-in` with the route `PUT /api/server/groups/{id}/trust`. The server SHALL show the count of active synchronized members to a caller that holds `server:read-principals` on the installation and SHALL hide it from another caller. The server SHALL store nothing, keep the stored object unchanged and write one denied audit entry. The server SHALL refuse the save when it cannot read the trust, the membership or the policy state.

#### Scenario: Approval rule names an untrusted provider-managed group
- **WHEN** a namespace administrator saves an approval rule that names a group with a mapping and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted`, stores no rule and writes one audit entry with the outcome `denied`

#### Scenario: Approval default names an untrusted provider-managed group
- **WHEN** a person saves an approval default that names a group with a member of the source `claim` and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and the stored default does not change

#### Scenario: Gate names an untrusted provider-managed group
- **WHEN** a person saves a gate whose condition or unless names a provider-managed group ID and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and stores no gate

#### Scenario: Access limit names an untrusted provider-managed group
- **WHEN** a person saves an access limit whose policy names a provider-managed group ID and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and stores no access limit

#### Scenario: Trusted group
- **WHEN** the group is trusted from the identity provider and the caller saves a policy that names the group
- **THEN** the server stores the policy

#### Scenario: Local group
- **WHEN** the rule names a group with a local source and local members only, with no mapping, and no trust
- **THEN** the server stores the rule

#### Scenario: Full sync
- **WHEN** full sync is on and the rule names a provider-managed group without its own trust
- **THEN** the server stores the rule

#### Scenario: Count for an authorized admin
- **WHEN** the caller holds `server:read-principals`, the group has four active members with the source `claim` and one member with the source `local`, and the save is refused
- **THEN** the refusal shows four synchronized members

#### Scenario: Count hidden from another caller
- **WHEN** the caller does not hold `server:read-principals` and the save is refused for an untrusted provider-managed group
- **THEN** the refusal names the group and the action and shows no synchronized member count

#### Scenario: Update removes the untrusted reference
- **WHEN** a person saves an object without the group that the stored object named and the new object names no untrusted provider-managed group
- **THEN** the server stores the new object

#### Scenario: State cannot be read
- **WHEN** the server cannot read the trust or the members of a named group during the save
- **THEN** the server answers 503 with the code `gate.unavailable` and stores nothing

### Requirement: A stored policy that names an untrusted provider-managed group fails closed

When a stored approval rule, approval default, gate or access limit names a provider-managed group that is not trusted and full sync is off, the server SHALL fail closed each policy decision that the object affects. An approval rule or an approval default SHALL accept no approval from the group and the requirement cannot be met. A gate SHALL refuse the change that it would otherwise allow or deny. An access limit SHALL forbid the action. The server SHALL NOT delete, rewrite, skip or weaken the stored object. A deny gate and an access limit SHALL stay deny rules. The decision record SHALL name the group and the missing trust. The server SHALL fail closed when it cannot read the group state.

#### Scenario: Stored approval rule names an untrusted provider-managed group
- **WHEN** a stored approval rule names a provider-managed group that is not trusted and a person of the group approves a change
- **THEN** the server does not count the approval and refuses the approval requirement

#### Scenario: Stored rule from a legacy state
- **WHEN** a stored rule from before this change or from a restored backup names a provider-managed group that is not trusted
- **THEN** the stored rule stays unchanged and its decision fails closed until the group is trusted or the rule changes

#### Scenario: Deny gate stays
- **WHEN** a stored deny gate names an untrusted provider-managed group
- **THEN** the gate refuses the change, the gate stays stored and the decision record names the group and the missing trust

#### Scenario: Access limit stays
- **WHEN** a stored access limit names an untrusted provider-managed group
- **THEN** the limit forbids the action, the limit stays stored and the decision record names the group and the missing trust

#### Scenario: Trust returns
- **WHEN** a site administrator trusts the group or a person changes the stored object to name no untrusted provider-managed group
- **THEN** the affected policy decisions evaluate normally

#### Scenario: State cannot be read during a decision
- **WHEN** the server cannot read the trust or the provider state of a group that a policy names during a decision
- **THEN** the decision fails closed and the server stores no policy change

### Requirement: Policy save, trust change and membership sync serialize

The save of a policy, a trust change and a membership sync on one group SHALL run one after the other in the transaction that locks the group row. No order SHALL leave a stored policy that names an untrusted provider-managed group without the fail-closed state, or a new provider membership after a trust clear, or a provider add to a policy-named local group without trust. The checks SHALL run on SQLite and PostgreSQL.

#### Scenario: Save and trust clear
- **WHEN** a save of a policy that names a trusted provider-managed group and a trust clear of the group run at the same time
- **THEN** either the save is refused, or the save commits before the trust clear and the stored policy fails closed

#### Scenario: Save and membership sync on a local group
- **WHEN** a save of a policy that names a local group and a provider add to the group run at the same time
- **THEN** either the provider add is refused, or the save sees a provider-managed untrusted group and is refused

#### Scenario: Trust clear and membership sync
- **WHEN** a trust clear of a group that a policy names and a provider add to the group run at the same time
- **THEN** either the add commits before the clear and the membership is flagged for review, or the add is refused after the clear
