## ADDED Requirements

### Requirement: Group read and member list show provider state, count, review and policy names

On `GET /api/server/groups/{id}` with the action `server:read-principals`, the server SHALL answer `providerManaged`, `providerMembers`, `reviewRequired`, `namedBy` and `namedByCount`. A provider-managed group has the source `local`, and a group mapping names it or a current membership has the source `claim`, `ldap` or `scim`. `providerManaged` SHALL be true only for a provider-managed group and false for a directory-managed group with a source other than `local`. `providerMembers` SHALL be the count of active memberships with the source `claim`, `ldap` or `scim`. `reviewRequired` SHALL be true only for a provider-managed group that is not trusted, has full sync off, is named by a policy and has at least one active provider membership. The server SHALL keep the members and SHALL clear the flag when the group is trusted again or no policy names it. `namedBy` SHALL list the approval rules, approval defaults, gates and access limits that name the group, at most 100 entries in the order of kind, scope and ID, and `namedByCount` SHALL be the full count. The server SHALL give no ID and no scope of a policy that the caller cannot read and mark that entry `readable` false. On `GET /api/server/groups/{id}/members` with the same action, each member row SHALL answer `source` and `reviewRequired`, where `reviewRequired` is true for a provider membership of a group with the review flag. The list of groups SHALL NOT get these fields. A caller without `server:read-principals` SHALL get the existing 403 and no count and no policy list.

#### Scenario: Group from the provider
- **WHEN** a site administrator reads a local group with four active members of the source `claim` and one local member
- **THEN** the answer shows `providerManaged` true, `providerMembers` 4 and the provider membership rows show their source

#### Scenario: Directory-managed group
- **WHEN** a site administrator reads a group with a source other than `local`
- **THEN** the answer shows `providerManaged` false and `reviewRequired` false, and a policy can name it without trust

#### Scenario: Trust loss flags existing memberships
- **WHEN** a site administrator clears the trust of a local group that a policy names and that has two provider members
- **THEN** the two members stay, the group read shows `reviewRequired` true and the member list shows `reviewRequired` true on each provider member

#### Scenario: Legacy untrusted policy
- **WHEN** a stored policy from before this change names a provider-managed local group without trust
- **THEN** the group read shows `providerManaged` true, `reviewRequired` true and the policy in `namedBy`

#### Scenario: Trust returns
- **WHEN** the site administrator trusts the group again
- **THEN** `reviewRequired` is false and the members stay

#### Scenario: Policy list cap
- **WHEN** 101 policies name the group
- **THEN** `namedBy` holds 100 entries and `namedByCount` is 101

#### Scenario: Unreadable policy
- **WHEN** the caller cannot read the gates of the namespace of a gate that names the group
- **THEN** `namedBy` lists a gate with `readable` false and with no ID and no scope

#### Scenario: List of groups
- **WHEN** a caller lists the groups
- **THEN** the answer has no `namedBy`, `namedByCount`, `providerManaged`, `providerMembers` or `reviewRequired` field

#### Scenario: Caller without read access
- **WHEN** a caller without `server:read-principals` reads the group
- **THEN** the server answers 403 and shows no count and no policy
