Issue: #4906 (also #2884).

## Why

**Persona: site administrator.** A site administrator maps the group claims of an identity provider to groups of the installation, and gives a group `token-manager` on a service principal of a namespace.

A member add through the principal service checks in its write transaction that the reach of the caller covers the reach of each target of the delegation grants of the group (requirement "Member add checks cover in its transaction"). A member add from a group claim ran no such check. The protected-group rule refuses a group with a sensitive action on the installation or on a principal of the installation. A group that holds `principal:manage-tokens` on a principal of a namespace is not protected, so a claim could add a person to it, and the person could then act as that principal with its grants.

## Decision

The owner decided on #4906: "add the cover check in the group-claims transaction too. The rule is that each layer must stop the attack alone, and the group mapper adapter makes the path reachable. Test it with a hostile case that fails when the check is removed. This also covers #2884." The fix of #2884 names whose reach: the reach of the member that the claim adds must cover the reach of the group, a member that does not cover it is not added, and the skip is audited.

## What Changes

- `groupclaims.Applier` takes a cover check (`groupclaims.CoverCheck`, the signature of `access.Service.GroupReachCheck`). For each add, it runs the check of the member, as a principal that is not an administrator, in the write transaction of the claims, with the reads of that transaction (`Tx.RunMemberCheck`). A refusal, and an error of the check, refuse the group with the audit entry `group-claim:refuse-member` and the reason `the member does not cover the reach of the group`. A member that holds the group already runs no check.
- A nil cover check refuses each add (fail closed).
- The applier reads the subject of the member before the transaction for the check, and reads it again in the transaction. A subject that changed fails the call closed with `principal.ErrNotSignInTarget`.
- `groupclaims.Target` holds the subject. The SQL stores fill it, implement `RunMemberCheck`, and take the cover check in `GroupClaimApplier`.
- The server wires `access.Service.GroupReachCheck` into the applier of the sign-in service.
- The guide `docs/guides/principals-and-groups.md` names the new reason and the way to let the person join.

## ADR check

- ADR 250 (defense in depth): the cover rule is its own layer; it does not rely on the protected-group rule, which refuses a different set of groups. Each guard has a test that fails when the guard is removed.
- ADR 362 (stable IDs): the check reads the member by the stable ID of the claims; the subject is read in the same call and compared in the transaction.
- No ADR conflicts.

## Open questions

none
