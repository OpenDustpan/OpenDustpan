## ADDED Requirements

### Requirement: A provider add needs trust when a policy names the group

When an approval rule, an approval default, a gate or an access limit names a group, the server SHALL require the trust of the group before an identity provider adds a member to it. The server SHALL refuse each new add from the identity provider to a policy-named group that is not trusted while full sync is off. The server SHALL write one audit entry `group-claim:refuse-member` with the outcome `denied` and the reason `the group is named by a policy without trust`, and it SHALL add no membership. A group that is trusted from the identity provider or a server with full sync on SHALL accept the add. The server SHALL keep the existing local members. The server SHALL refuse the add when it cannot read the policy or trust state. A refused add SHALL stop no other group of the same sign-in and no other namespace. A person who is already a member gets no new membership and no second row.

#### Scenario: Local group that a rule names
- **WHEN** a local group first controls an approval rule, a mapping names the group, and a sign-in adds a person to the group without trust
- **THEN** the person signs in with no membership in the group and one audit entry `group-claim:refuse-member` names the policy

#### Scenario: A group that a gate or an access limit names
- **WHEN** a policy-named group that is not trusted receives a provider add
- **THEN** the server adds no membership

#### Scenario: Ordinary directory sync in another group
- **WHEN** the group claims name a group that a policy names without trust and another group that no policy names
- **THEN** the server adds the membership in the ordinary group, refuses the membership in the policy-named group and signs the person in

#### Scenario: Trusted group
- **WHEN** the group is trusted from the identity provider and a claim adds a member
- **THEN** the server adds the membership and the audit entry names the trust

#### Scenario: Full sync
- **WHEN** full sync is on and a policy names a group without its own trust
- **THEN** the server adds the membership

#### Scenario: Policies cannot be read
- **WHEN** the read of the policies that name the group fails during a sign-in
- **THEN** the server adds no membership and writes one audit entry with the outcome `denied`

#### Scenario: Existing member
- **WHEN** the person is already a member of the policy-named group
- **THEN** the membership stays and the check writes no second membership

### Requirement: A claim removal continues and names the policy

When the group claims of a person no longer name a group, the server SHALL remove or suspend the membership even when a policy names an untrusted provider-managed group. The server SHALL write an audit entry that names the first policy and the count of policies that name the group. The server SHALL follow ADR 70 decision 20: a removal from a protected group suspends the membership while full sync is off, and ends it while full sync is on. When the server cannot read the policies, the removal SHALL run and the audit entry SHALL say that the server could not read the policies.

#### Scenario: Removal from an untrusted policy group
- **WHEN** a removal by a claim ends or suspends a membership in a group that a gate or an access limit names without trust
- **THEN** the membership ends or suspends, and the audit entry names the policy

#### Scenario: Policy read fails
- **WHEN** the policy read fails during a removal by a claim
- **THEN** the membership still ends or suspends, and the audit entry says that the server could not read the policies

#### Scenario: Full sync on
- **WHEN** full sync is on and the identity provider removes a member from a protected policy-named group
- **THEN** the membership ends at once, the audit entry names the policy and the change `fullSync` with the value `on`

### Requirement: Group reads show the provider state, count and review flag

The server SHALL show the provider-managed state, the count of active members with the source `claim`, `ldap` or `scim`, and the review flag on `GET /api/server/groups/{id}` to a caller with `server:read-principals`. The member list `GET /api/server/groups/{id}/members` SHALL show the source and the review flag on each membership. The review flag SHALL be true for each provider membership of a group that is provider-managed, is not trusted, has full sync off and is named by a policy. The server SHALL keep the members and SHALL clear the flag when the group is trusted again or no policy names the group. The server SHALL hide these fields and the policy list from a caller that lacks `server:read-principals`.

#### Scenario: Group from the provider
- **WHEN** a site administrator reads a group with four active members of the source `claim` and one local member
- **THEN** the answer shows `providerManaged` true, `providerMembers` 4 and the provider membership rows show their source

#### Scenario: Trust loss flags existing memberships
- **WHEN** a site administrator clears the trust of a group that a policy names and that has two provider members
- **THEN** the two members stay, the group read shows `reviewRequired` true and the member list shows `reviewRequired` true on each provider member

#### Scenario: Legacy untrusted policy
- **WHEN** a stored policy from before this change names a provider-managed group without trust
- **THEN** the group read shows `providerManaged` true, `reviewRequired` true and the policy in `namedBy`

#### Scenario: Trust returns
- **WHEN** the site administrator trusts the group again
- **THEN** `reviewRequired` is false and the members stay

#### Scenario: Caller without read access
- **WHEN** a caller without `server:read-principals` reads the group
- **THEN** the server answers 403 and shows no count and no policy

### Requirement: The trust write and group read show the policies that name the group

When a site administrator sets the trust of a group, the server SHALL answer with status 200 and the list `namedBy` of approval rules, approval defaults, gates and access limits that name the group. The group read SHALL show the same list and its full count. The server SHALL give no ID and no scope of a policy that the caller cannot read and SHALL mark that entry `readable` false. The list SHALL have at most 100 entries. A trust change SHALL keep its action `server:manage-sign-in`, its fresh authentication and its reach check. The server SHALL write `policyReviewRequired` and the policy count in the audit entry when the change can affect a policy. `DELETE` of the trust path SHALL stay 204.

#### Scenario: Set the trust
- **WHEN** a site administrator sets the trust of a group that an approval rule names
- **THEN** the answer is 200 and lists the approval rule with its ID and scope

#### Scenario: Policy that the caller cannot read
- **WHEN** the caller cannot read the gates of the namespace of a gate that names the group
- **THEN** the answer lists a gate with `readable` false and with no ID and no scope

#### Scenario: More than 100 policies
- **WHEN** 101 policies name the group
- **THEN** `namedBy` holds 100 entries and `namedByCount` is 101

#### Scenario: Trust clear affects a policy
- **WHEN** a site administrator clears the trust of a group that a policy names and has provider members
- **THEN** the audit entry has `policyReviewRequired` true and the policy count

#### Scenario: Namespace administrator sets trust
- **WHEN** a caller without `server:manage-sign-in` sets the trust of a group
- **THEN** the server answers 403 and the trust does not change

### Requirement: Full sync keeps its safeguards

Full sync SHALL count as the trust of every group for policy saves, provider adds and policy decisions. Turning full sync on or off SHALL need a site administrator and, while the fresh authentication setting is on, a fresh authentication. The change SHALL write an audit entry and SHALL NOT change a break-glass account. While full sync is on, each removal by the identity provider SHALL end the membership. When full sync goes off, each group without its own trust SHALL follow the trust-loss rules: no new provider add, review flag on existing provider memberships and fail-closed policy decisions.

#### Scenario: Full sync on
- **WHEN** full sync is on and a policy names a provider-managed group without its own trust
- **THEN** the policy save and the provider add succeed

#### Scenario: Full sync off
- **WHEN** a site administrator turns full sync off while a policy names a provider-managed group without its own trust
- **THEN** the next provider add is refused, the existing provider memberships are flagged for review and the affected policy decisions fail closed

#### Scenario: Fresh step required
- **WHEN** the fresh authentication setting is on and a site administrator changes full sync with a stale sign-in
- **THEN** the server answers 403 with the code `mfa.fresh-step-required` and the setting does not change

#### Scenario: Break-glass account
- **WHEN** full sync is on and the identity provider removes a member of a group who is a break-glass account
- **THEN** the break-glass membership stays
