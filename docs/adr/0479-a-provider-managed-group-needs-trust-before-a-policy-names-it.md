# 479. A provider-managed group needs trust before a policy names it

Status: accepted · 2026-12-31. Records the decision of the project owner of 31 December 2026 on issue #621.

Changes:

- Extends ADR 70 decision 13: adds a separate policy-save and provider-add trust rule for a provider-managed group. A policy reference does not change the protected state of a group.

## Context

ADR 70 decision 13 says that a group is protected when its reach holds a sensitive action that is not confined to one namespace. ADR 470 extends decision 13. A data action on the installation also protects its group. The identity provider cannot add a member to a protected group unless a person trusts the group (decisions 14 and 16).

That rule reads the grants of a group. It does not read the objects that name the group.

An approval rule, an approval default, a gate and an access limit can name a group. A member of that group can then approve a change, pass a gate or lift a limit. A holder of `namespace:manage-gates` can save such an object. A group mapping and the group claims of a sign-in can add the member from the identity provider.

#6115 proposed that a reference from such an object makes the group protected. Then a namespace administrator who names a group in a rule stops the members that the identity provider adds to the group. The owner rejected that cost. This decision puts the trust check at the policy save and before provider additions.

The store refuses a trust change for a group that a directory keeps. The answer is `409` with `principal.managed-by-directory`. A directory-managed group is not provider-managed for this rule. Its directory keeps its members, and ordinary directory synchronization continues.

## Decision

1. **A policy names a provider-managed group only with trust (owner, 2026-12-31).** A provider-managed group has the source `local`. A group mapping names it, or a current membership has the source `claim`, `ldap` or `scim`. A group with a source other than `local` is directory-managed. The directory keeps its members. The trust route refuses it with `409` `principal.managed-by-directory`. The policy-save and provider-add trust rules do not apply to a directory-managed group. A policy may name it without trust. The server checks an approval rule, an approval default, a gate and an access limit before it stores the object. It requires the trust of each provider-managed group that the object names (ADR 70 decision 16), or full sync (decision 17). The rule is separate from the protected-group rule of decision 13. A policy reference does not change the protected state of a group. A refused save stores nothing and changes no active object. The refusal names the group and the action that helps. A site administrator sets the trust with `PUT /api/server/groups/{id}/trust`, with `server:manage-sign-in`. A caller that may read the principals also gets the count of active synchronized members. The server refuses the save when it cannot read the trust or the members of a group.
2. **A reference does not stop ordinary sync (owner, 2026-12-31).** A policy that names a group does not change the protected state of the group. Ordinary directory synchronization continues across namespaces for each group that no policy names. It continues for each trusted group too. It continues for each directory-managed group. A namespace administrator cannot stop the synchronization of the installation by naming a group in a policy. The save of an untrusted provider-managed group fails. A policy that names a local group changes no membership. A refused group does not stop the synchronization of another group.
3. **Both orders need trust (owner, 2026-12-31).** A local group can already control a policy. The server then requires the trust of the group before it enables provider additions to that group. Such an addition is a group mapping that names the group, a SCIM group, or the first provider membership. The mapping write must refuse before it stores the mapping. Its refusal is separate from the claim add refusal. The membership function of ADR 70 decision 18 refuses the add when a policy names the group. The group is not trusted in that case, unless full sync is on. The local members stay.
4. **Trust loss and legacy references fail closed (owner, 2026-12-31).** The trust of such a group can end. Full sync can go off. A stored or restored object can name a provider-managed group without trust. The server then does these steps:
   - It refuses each new add from the identity provider to the group. It writes the reason in the audit entry of the refusal.
   - It flags each existing membership of a provider source in the group for review. An administrator that may read the principals sees the flag.
   - It fails closed each policy decision that the object affects. An approval rule or approval default accepts no approval from the group. A gate or an access limit refuses the change that it would otherwise allow or deny. The server does not delete, rewrite, skip or weaken the stored object. A deny gate and an access limit stay deny rules.
   - It continues each removal from the identity provider, under ADR 70 decisions 20 and 21. It writes an audit entry that names the policy. The existing suspension, last-site-administrator and break-glass rules stay.
5. **Full sync keeps its safeguards (owner, 2026-12-31).** ADR 70 decision 17 does not change. Full sync counts as the trust of every provider-managed group. A change of full sync needs a fresh authentication and writes an audit entry. Full sync never changes a break-glass account.
6. **The rule has one reader.** As in ADR 470, one function decides whether a group is provider-managed and without trust. Each caller uses it. The callers are the flag and the read of a group, the save of a policy, the group mapping write, the group claims and SCIM. They also include the evaluation of a gate, an approval and an access limit, and the trust change. A failed read fails closed.

## Consequences

- A namespace administrator who needs an approval group from the identity provider asks a site administrator to trust the group first. The refusal gives the count of synchronized members to a caller that may read the principals.
- A policy stored before this rule, or restored from a backup, stays. Its decisions fail closed until a site administrator trusts the group or a person changes or deletes the policy. No migration changes a stored policy.
- A directory-managed group needs no trust for a policy. Its directory keeps its members, and a policy may name it.
- The read of a group shows its synchronized member count and the policies that name it. It marks a review for a provider-managed group without trust.
- No schema column holds the rule. The check reads the trust of the group, its mapping, its memberships and the policies. The read derives the review flag from the state of the group.
- The save of a policy, a trust change and a mapping write each lock the group row. A membership synchronization also locks it. These run one after the other. The tests cover each order on SQLite and PostgreSQL.
- The implementation must update the guides for group trust, approval rules and LDAP sign-in to state the rule. It must add the terms provider-managed group and directory-managed group to `GLOSSARY.md`.
