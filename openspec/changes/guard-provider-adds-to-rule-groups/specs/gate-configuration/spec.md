## ADDED Requirements

### Requirement: A policy save refuses an untrusted provider-managed group

When a person saves an approval rule, an approval default, a gate or an access limit that names a group, the server SHALL check the group before the object is stored or active. For an access limit, the check SHALL include each group in the policy clauses and in the principal scope. A provider-managed group has the source `local`, and a group mapping names it or a current membership has the source `claim`, `ldap` or `scim`. A group with a source other than `local` is directory-managed; this requirement does not apply to it. When a named group is provider-managed, is not trusted from the identity provider and full sync is off, the server SHALL refuse the save with status 409 and the code `gate.group-untrusted`. The refusal SHALL name the group and the action `server:manage-sign-in` with the route `PUT /api/server/groups/{id}/trust`. The server SHALL show the count of active members with a provider source to a caller that holds `server:read-principals` on the installation and SHALL hide it from another caller. The server SHALL store nothing, keep the stored object unchanged and write one denied audit entry. The server SHALL refuse the save when it cannot read the trust, the membership or the policy state.

#### Scenario: Approval rule names an untrusted provider-managed group
- **WHEN** a namespace administrator saves an approval rule that names a local group with a mapping and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted`, stores no rule and writes one audit entry with the outcome `denied`

#### Scenario: Approval default names an untrusted provider-managed group
- **WHEN** a person saves an approval default that names a local group with a member of the source `claim` and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and the stored default does not change

#### Scenario: Gate names an untrusted provider-managed group
- **WHEN** a person saves a gate whose condition or unless names a local provider-managed group ID and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and stores no gate

#### Scenario: Access limit names an untrusted provider-managed group
- **WHEN** a person saves an access limit whose policy names a local provider-managed group ID and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and stores no access limit

#### Scenario: Access limit principal scope names an untrusted provider-managed group
- **WHEN** a person saves an access limit whose principal scope names a local provider-managed group ID and no trust
- **THEN** the server answers 409 with the code `gate.group-untrusted` and stores no access limit

#### Scenario: Trusted group
- **WHEN** the local group is trusted from the identity provider and the caller saves a policy that names the group
- **THEN** the server stores the policy

#### Scenario: Local group without provider management
- **WHEN** the rule names a local group with local members only, no mapping and no provider membership, and no trust
- **THEN** the server stores the rule

#### Scenario: Directory-managed group
- **WHEN** the rule names a group with a source other than `local` and the caller holds `namespace:manage-gates`
- **THEN** the server stores the rule without a trust check, and the trust route still refuses a trust change for that group with 409 `principal.managed-by-directory`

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

### Requirement: Policy save, trust change and membership sync serialize

The save of a policy, a trust change, a mapping write and a membership sync on one group SHALL run one after the other in the transaction that locks the group row. No order SHALL leave a stored policy that names an untrusted provider-managed group without the fail-closed state, or a new provider membership after a trust clear, or a provider add to a policy-named local group without trust. For a local group, a save that commits first SHALL succeed and the later provider add SHALL be refused; a provider add that commits first SHALL succeed and the later save SHALL be refused. The checks SHALL run on SQLite and PostgreSQL.

#### Scenario: Save and trust clear
- **WHEN** a save of a policy that names a trusted provider-managed group and a trust clear of the group run at the same time
- **THEN** either the save is refused, or the save commits before the trust clear and the stored policy fails closed

#### Scenario: Save commits first on a local group
- **WHEN** a save of a policy that names a local group commits before a provider add to the group
- **THEN** the save succeeds, the later provider add is refused for the policy-named untrusted group and no membership is added

#### Scenario: Provider add commits first on a local group
- **WHEN** a provider add to a local group commits before a save of a policy that names the group
- **THEN** the add succeeds, the group is provider-managed, the later save is refused with 409 `gate.group-untrusted`, and no policy is stored

#### Scenario: Trust clear and membership sync
- **WHEN** a trust clear of a group that a policy names and a provider add to the group run at the same time
- **THEN** either the add commits before the clear and the membership is flagged for review, or the add is refused after the clear
