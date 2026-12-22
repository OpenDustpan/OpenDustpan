---
version: 1
---

Issue: #2688, #617.

## Why

**Persona: site administrator.** ADR 70 decision 20 says that a removal by the identity provider from a protected group suspends the membership: the member loses the rights of the group at once, and the record stays. Main ends the membership instead, so a wrong or hostile group claim deletes the record of a membership in a group that holds administrator actions, and nobody can see what it was. The conformance suite of the group claim applier skips the cases of this rule with the reason "no data".

What main already does (checked on the current main):

- `group_members` has `state` and `suspended_at_ms`. `SubjectsOfEnabledCaller` and `CountSiteAdministrators` read active memberships only, so a suspended membership gives no rights.
- The applier refuses an add to a protected or a closed group, and the sign-in counts `Removed` and `Suspended` of the result for the mass removal alert (#618 is closed).

## What Changes

- The port `groupclaims.Tx` adds `SuspendMember`. Both stores implement it with the guard of the last site administrator, as `EndMember` does.
- The applier suspends, in place of an end, a membership in a protected group that the claims no longer name. A missing check, a failed check and a group with no answer count as protected: the removal fails closed to a suspension. Each suspension writes `group-claim:suspend-member` with the reason `the group is protected`.
- The claims never end or activate a suspended membership.
- The conformance cases `ARemovalFromAProtectedGroupSuspendsTheMembership`, `ASuspendedMembershipThatTheClaimsNameAgainStaysSuspended` and `RemovalsCountForTheMassSuspensionAlert` run, and a case for a failed check is added.
- The guide and the catalog of code rules state the rule.

Out of scope, each with its own issue: the trust of a group (#615) and full sync (#619), whose cases stay skipped; the end of a suspension after 30 days, the restore and the pin routes (#617, steps 3 to 5).

Upgrade path: none. No tag shipped group claims.

## ADR check

- ADR 70 decisions 14, 18, 20 and 21: this change does decision 20 for group claims and keeps the count of decision 21.
- ADR 70 decision 26 and the last-site-administrator rule: a suspension that would leave no site administrator is refused.

## Open questions

none
