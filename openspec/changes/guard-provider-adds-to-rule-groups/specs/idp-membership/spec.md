## ADDED Requirements

### Requirement: A provider add needs trust when a policy names the group

When an approval rule, an approval default, a gate or an access limit names a local group, the server SHALL require the trust of the group before an identity provider adds a member to it. The server SHALL refuse each new add from the identity provider to a policy-named group that is not trusted while full sync is off. The server SHALL write one audit entry `group-claim:refuse-member` with the outcome `denied` and the reason `the group is named by a policy without trust`, and it SHALL add no membership. The server SHALL refuse the add when it cannot read the policy or trust state. The policy check SHALL only add this refusal condition. It SHALL NOT replace or weaken the existing closed-switch refusal, the protected-group refusal, the directory-source refusal, the cover check, the last-site-administrator refusal or the break-glass rules. The trust of the group or full sync SHALL lift only the protected-group rule and this policy check; the other checks SHALL still apply. A directory-managed group with a source other than `local` is not subject to this policy check. The server SHALL keep the local members. A refused add SHALL stop no other group of the same sign-in and no other namespace. A person who is already a member gets no new membership, no second row and no new refusal from this check.

#### Scenario: Local group that a rule names
- **WHEN** a local group first controls an approval rule, a mapping names the group, and a sign-in adds a person to the group without trust
- **THEN** the person signs in with no membership in the group and one audit entry `group-claim:refuse-member` names the policy

#### Scenario: A group that a gate or an access limit names
- **WHEN** a policy-named local group that is not trusted receives a provider add
- **THEN** the server adds no membership and writes `group-claim:refuse-member`

#### Scenario: Ordinary directory sync in another group
- **WHEN** the group claims name a group that a policy names without trust and another group that no policy names
- **THEN** the server adds the membership in the ordinary group, refuses the membership in the policy-named group and signs the person in

#### Scenario: Trusted group still meets the existing checks
- **WHEN** the group is trusted from the identity provider, a claim adds a member, and the closed switch is on
- **THEN** the server still refuses the add with the existing closed-switch reason and writes no membership

#### Scenario: Trusted group that does not cover the member
- **WHEN** the group is trusted and policy-named, the group acts as a service principal, and the reach of the person does not cover the service principal
- **THEN** the server still refuses the add with the existing cover reason and writes no membership

#### Scenario: Full sync still meets the existing checks
- **WHEN** full sync is on, a policy names the group, and the group is closed with the switch
- **THEN** the server still refuses the add with the existing closed-switch reason

#### Scenario: A protected group without trust
- **WHEN** a policy-named group is protected and not trusted, and a claim adds a new member
- **THEN** the server refuses the add with the existing protected-group reason and writes no membership

#### Scenario: Policies cannot be read
- **WHEN** the read of the policies that name the group fails during a sign-in
- **THEN** the server adds no membership and writes one audit entry with the outcome `denied`

#### Scenario: Existing member
- **WHEN** the person is already a member of the policy-named group
- **THEN** the membership stays, no second row is added and this check writes no new refusal

#### Scenario: Directory-managed group
- **WHEN** the group has the source `ldap` or `scim` and a policy names it
- **THEN** this policy trust check does not apply, and the existing directory-source rule decides the add

### Requirement: A mapping write needs trust before it enables provider additions

When a group mapping write names a local group that a policy names, the server SHALL require the trust of the group before it stores the mapping while full sync is off. The server SHALL refuse the mapping write before it stores the mapping when the group is not trusted. The mapping write refusal SHALL NOT write `group-claim:refuse-member`, because it stores no membership; it is a refusal of the mapping write and the mapping route (#621) writes the mapping route's denial audit entry. A group that is trusted or a server with full sync on SHALL store the mapping when the other mapping checks pass. A directory-managed group keeps its existing `409` `principal.managed-by-directory` refusal from the mapping store, and this trust rule does not apply to it. The mapping route does not exist in this change; the rule and its task belong to #621.

#### Scenario: Mapping write names a policy-named untrusted local group
- **WHEN** a mapping write names a local group that an approval rule names and the group has no trust
- **THEN** the server stores no mapping, refuses the mapping write and writes no `group-claim:refuse-member` entry

#### Scenario: Trusted policy-named local group
- **WHEN** the local group is trusted and the mapping write passes the other checks
- **THEN** the server stores the mapping

#### Scenario: Full sync on
- **WHEN** full sync is on and a mapping write names a policy-named local group without its own trust
- **THEN** the server stores the mapping

#### Scenario: Directory-managed group
- **WHEN** a mapping write names a group with a source other than `local`
- **THEN** the mapping store keeps its existing `409` `principal.managed-by-directory` refusal and writes no mapping

### Requirement: A claim removal continues and names the policy

When the group claims of a person no longer name a group, the server SHALL apply the existing removal rules without adding a refusal for the policy trust rule. The server SHALL write an audit entry that names the first policy and the count of policies that name the group when the removal runs. The existing rules SHALL decide the result: a removal from a protected group suspends the membership while full sync is off and ends it while full sync is on (ADR 70 decision 20); the last-site-administrator refusal, the break-glass membership rule and the mass-removal alert SHALL keep their outcomes. When the server cannot read the policies, the removal SHALL run and the audit entry SHALL say that the server could not read the policies. The policy trust check SHALL NOT block a removal.

#### Scenario: Removal from an untrusted policy group
- **WHEN** a removal by a claim ends or suspends a membership in a group that a gate or an access limit names without trust
- **THEN** the membership ends or suspends under the existing rules, and the audit entry names the policy

#### Scenario: Policy read fails
- **WHEN** the policy read fails during a removal by a claim
- **THEN** the membership still ends or suspends under the existing rules, and the audit entry says that the server could not read the policies

#### Scenario: Full sync on
- **WHEN** full sync is on and the identity provider removes a member from a protected policy-named group
- **THEN** the membership ends at once under the existing full-sync rule, the audit entry names the policy and the change `fullSync` with the value `on`

#### Scenario: Last site administrator
- **WHEN** a removal by a claim would leave no site administrator that can sign in
- **THEN** the server keeps the membership and writes the existing refusal, as today

#### Scenario: Break-glass member
- **WHEN** a removal by the identity provider targets a break-glass membership
- **THEN** the existing break-glass rule keeps the membership, as today

### Requirement: Trust loss flags existing provider memberships for review

When a local group is provider-managed, is not trusted, has full sync off, a policy names it and at least one active membership has a provider source, the server SHALL flag each existing provider membership in the group for review. The flag SHALL be derived from the current state. The server SHALL keep the members and SHALL clear the flag when the group is trusted again or no policy names the group. A directory-managed group SHALL NOT get this review flag. The server SHALL show the flag on the group read and on each provider membership row to a caller that may read the principals.

#### Scenario: Trust loss flags existing memberships
- **WHEN** a site administrator clears the trust of a local group that a policy names and that has two provider members
- **THEN** the two members stay, the group read shows `reviewRequired` true and the member list shows `reviewRequired` true on each provider member

#### Scenario: Legacy untrusted policy
- **WHEN** a stored policy from before this change names a provider-managed local group without trust
- **THEN** the group read shows `providerManaged` true, `reviewRequired` true and the policy in `namedBy`

#### Scenario: Trust returns
- **WHEN** the site administrator trusts the group again
- **THEN** `reviewRequired` is false and the members stay

#### Scenario: Directory-managed group
- **WHEN** a policy names a directory-managed group with a source other than `local`
- **THEN** `providerManaged` is false and `reviewRequired` is false, and the directory continues to keep the members
