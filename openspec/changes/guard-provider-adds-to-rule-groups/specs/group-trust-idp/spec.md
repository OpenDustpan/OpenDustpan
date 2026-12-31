## ADDED Requirements

### Requirement: Trust write shows policy names and audits set and clear

When a site administrator sets the trust of a group, the server SHALL answer with status 200 and the fields `setBy`, `setAt`, `namedBy` and `namedByCount` in place of the current `204` answer. `setBy` and `setAt` SHALL keep the existing `groupTrustResponse` shape for the stored trust: the setter subject and the change time as an RFC 3339 string in UTC. `namedBy` SHALL list the approval rules, approval defaults, gates and access limits that name the group, at most 100 entries, in the order of kind, scope and ID. `namedByCount` SHALL be the full count. The server SHALL give no ID and no scope of a policy that the caller cannot read and SHALL mark that entry `readable` false. `DELETE /api/server/groups/{id}/trust` SHALL stay `204`. A trust change SHALL keep its action `server:manage-sign-in`, its fresh authentication and its reach check. A trust change of a directory-managed group SHALL keep its `409` `principal.managed-by-directory` refusal and SHALL change no trust. The audit entry of a trust change SHALL keep `trustedFromIdentityProvider` with the old and the new value. When `namedByCount` is above 0, the entry SHALL also carry `namedByCount`, and it SHALL carry `policyReviewRequired`: false on a set; on a clear, true when the group is provider-managed, full sync is off and the group has a provider membership, otherwise false. When the policy read fails, the trust change SHALL still run, and the entry SHALL carry `policyRead` with the value `unavailable`, no `namedByCount` and no `policyReviewRequired`. The existing refusals for a missing action, a stale fresh step, an uncovered reach, malformed input and an unknown group SHALL stay.

#### Scenario: Set the trust
- **WHEN** a site administrator sets the trust of a local group that an approval rule names
- **THEN** the answer is 200 with `setBy`, `setAt`, `namedBy` listing the approval rule with its ID and scope, and `namedByCount` 1, and the audit entry has `policyReviewRequired` false and `namedByCount` 1

#### Scenario: Policy that the caller cannot read
- **WHEN** the caller cannot read the gates of the namespace of a gate that names the group
- **THEN** the answer lists a gate with `readable` false and with no ID and no scope

#### Scenario: More than 100 policies
- **WHEN** 101 policies name the group
- **THEN** `namedBy` holds 100 entries and `namedByCount` is 101

#### Scenario: Clear trust affects a policy
- **WHEN** a site administrator clears the trust of a local provider-managed group that a policy names and that has a provider member
- **THEN** the audit entry has `policyReviewRequired` true and `namedByCount`

#### Scenario: Clear trust without a provider member
- **WHEN** a site administrator clears the trust of a local group that a policy names and that has no provider member
- **THEN** the audit entry has `policyReviewRequired` false and `namedByCount`

#### Scenario: Set trust clears the review
- **WHEN** a site administrator sets the trust of a local group that a policy names
- **THEN** the audit entry has `policyReviewRequired` false

#### Scenario: Policy read fails
- **WHEN** the server cannot read the policies that name the group during a trust change
- **THEN** the trust change still commits, and the audit entry has `policyRead` `unavailable`, no `namedByCount` and no `policyReviewRequired`

#### Scenario: Directory-managed group
- **WHEN** a site administrator sets or clears the trust of a group with a source other than `local`
- **THEN** the server answers 409 with the code `principal.managed-by-directory`, changes no trust, and writes one failure audit entry

#### Scenario: Namespace administrator sets trust
- **WHEN** a caller without `server:manage-sign-in` sets the trust of a group
- **THEN** the server answers 403 and the trust does not change
