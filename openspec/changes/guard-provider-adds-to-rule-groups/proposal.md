# Require trust before a provider-managed group controls a policy

## Why

**Persona: site administrator.** A site administrator connects an identity provider and wants a team to approve changes with a group of that provider. The site administrator must agree before a group that the provider fills controls an approval rule, an approval default, a gate or an access limit. A namespace administrator must not be able to give that control to a provider-managed group alone. A namespace administrator also must not be able to stop directory synchronization for the installation by naming a group in a policy.

An approval rule, an approval default, a gate or an access limit can name a group. A new member of that group can then approve, pass a gate or lift a limit. The server requires a site administrator when a person adds a member to such a group by hand. The server does not check the trust of the group when a namespace administrator saves the policy, or when a group claim adds the member at sign-in.

No route writes a group mapping today. The change must have its answer before the mapping routes (#621) or SCIM (`openspec/changes/scim`) land.

### Evidence

A temporary e2e test on SQLite with the LDAP test directory, on the head of #6111, gave these answers. The test seeded the mapping in the store.

| Step | Answer |
| --- | --- |
| A person with `admin` on one namespace saves an approval rule. The rule names a group that a mapping fills. | `200`. The answer does not name the provider. |
| The same person reads the group. | `403`, `server:read-principals` is missing. |
| A person with `server:manage-groups` adds a member to the group by hand. | `403`, `only a site administrator can add a member`. |
| The directory adds a person to its group, and this person signs in. | The person is a member of the approver group. |

The save of a policy does not check the trust of a group. These commands find no such check on main:

```text
$ rg -n "Trusted|GroupTrust|provider-managed|ProviderManaged|FullSync" pkg/gate/config.go pkg/gate/config_objects.go pkg/gate/approvers_check.go pkg/gate/engine.go
$
$ rg -n "LimitGroups|LimitLiftedBy|GroupUntrusted" internal/store/groupclaims pkg/principal
$
```

The functions that save the four objects are `PutApprovalDefault` and `PutApprovalRule` in `pkg/gate/config.go`, and `PutGate` and `PutAccessLimit` in `pkg/gate/config_objects.go`. `checkApprovers` in `pkg/gate/approvers_check.go` resolves group names and counts the people who can approve. It reads no trust. `ApplyGroupClaims` in `internal/store/groupclaims/groupclaims.go` applies the group claims of a sign-in. It reads no policy.

## User path

1. A namespace administrator saves an approval rule that names the group `platform`. The group has a mapping or a member from the identity provider, and no person trusts the group. The server answers `409` with the code `gate.group-untrusted` and stores no rule. The message names the group and the action that helps: a site administrator sets the trust with `PUT /api/server/groups/{id}/trust`, with `server:manage-sign-in`. A caller that may read the principals sees the count of active synchronized members of the group. Another caller sees no count.
2. A site administrator reads the group with `GET /api/server/groups/{id}`. The answer shows `providerManaged: true`, the synchronized member count `providerMembers: 4`, and no trust. The site administrator sets the trust with `PUT /api/server/groups/{id}/trust`. The answer is `200` and lists the approval rules, approval defaults, gates and access limits that name the group.
3. The namespace administrator saves the rule again. The server stores the rule.
4. A person joins the team in the directory and signs in. The membership is added, and the audit entry names the trusted group.
5. The site administrator ends the trust with `DELETE /api/server/groups/{id}/trust`. The four members stay in the group. The server flags each of them for review on the group read and on the member list. The next sign-in that would add a member writes `group-claim:refuse-member` and adds no membership. A decision that the approval rule, a gate or an access limit would allow or deny fails closed until the trust returns or a person changes the policy. A deny gate and an access limit stay deny rules. A removal from the group by the identity provider still runs, and its audit entry names the policy.
6. The site administrator sets the trust again, or a person saves the policy without the group. The policy decisions work again, and the review flag clears.

Another order also works. A local group first controls an approval rule. A person later writes a mapping for that group. The server requires the trust of the group before the identity provider adds a member. A refused add writes `group-claim:refuse-member`, and the synchronization of each other group continues. A namespace administrator cannot stop the synchronization of the installation by naming a group in a policy.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Save of a policy that names an untrusted provider-managed group | `409` `gate.group-untrusted`, the group, the action `server:manage-sign-in`, and the synchronized member count when the caller may read the principals | `PUT /api/server/groups/{id}/trust` |
| Save or read when the trust or members cannot be read | `503` `gate.unavailable`, and the server stores nothing | `curl "$SERVER/health/ready"`, then repeat the call |
| Add by the identity provider to a group that a policy names without trust | The sign-in works, no membership is added, and the audit log has `group-claim:refuse-member` | `PUT /api/server/groups/{id}/trust` |
| Policy decision on an object that names an untrusted provider-managed group | The decision fails closed and names the group and the untrusted state | `PUT /api/server/groups/{id}/trust`, or change the policy |

## What Changes

- The save of an approval rule, an approval default, a gate or an access limit refuses a reference to a provider-managed group that is not trusted from the identity provider. The check runs before the object is active, in the transaction of the save. The refusal names the group and the action that helps. It shows the count of active synchronized members to a caller that may read the principals and hides the count from another caller. A failed read refuses the save.
- A group is provider-managed when its source is a directory, a group mapping names it, or a current membership has the source `claim`, `ldap` or `scim`.
- If a local group already controls a policy, the server requires the trust of the group before it enables provider additions to that group. The membership function refuses each new provider add while a policy names the untrusted group, unless full sync is on. Existing local members stay.
- A policy reference does not change the protected state of a group. Ordinary directory synchronization continues across namespaces. A namespace administrator cannot stop global synchronization by naming a group in a policy. A refused group does not stop the synchronization of another group.
- On trust loss, on full sync off, or on a stored or restored policy that names an untrusted provider-managed group, the server refuses new provider adds, flags each existing provider membership for review, and fails closed each affected policy decision. The server does not delete, rewrite, skip or weaken the stored policy. A deny gate and an access limit stay deny rules. Removals by the identity provider continue, and their audit entry names the policy.
- `GET /api/server/groups/{id}` and the member list show the provider-managed state, the synchronized member count and the review flag to a caller that may read the principals. `PUT /api/server/groups/{id}/trust` and the group read show the policies that name the group, with no ID and no scope of an object that the caller cannot read.
- Full sync keeps the safeguards of ADR 70 decision 17. It counts as the trust of every group. A change of full sync needs a fresh authentication and writes an audit entry. Full sync never changes a break-glass account. When full sync goes off, a group without trust follows the trust-loss rules.
- The save of a policy, a trust change and a membership synchronization run one after the other on the row of the group. Tests cover each order on SQLite and PostgreSQL.
- SCIM gets the same checks, because it uses the same membership function. ADR 479 extends ADR 70 decision 13.

Not in this change: the mapping routes, SCIM and the full sync setting.

## Capabilities

### Modified Capabilities

- `idp-membership`: the trust requirement for provider adds to a policy-named group, the entry of the removal, the review flag, the trust answers and the full sync behaviour.
- `gate-configuration`: the refusal at policy save, the fail-closed decision, the read fields and the concurrent-save rules.

## ADR check

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (the project owner decided D1 to D8. Decisions 12 to 22 are D7).

- Decision 13: "A group is protected when its reach holds a sensitive action that is not confined to one namespace." ADR 470 extends it with a data role on the installation. ADR 479 extends it with a provider-managed group that a policy names.
- Decision 14: "The identity provider cannot add a member to a protected group. The server refuses the add."
- Decision 16: "A person can set a group, protected or not, to "trusted from the identity provider". Then decision 14 does not apply to the group."
- Decision 17: "The identity provider is then trusted for every group, and each removal is final."
- Decision 18: "One rule for SCIM and for sign-in claims."
- Decision 20: "A removal from a protected group suspends the membership."
- Changed by, for these decisions: ADR 142 and ADR 354 (decision 13), ADR 222 and ADR 227 (decisions 16 and 17), ADR 332 (decisions 14 and 16), ADR 470 (decision 13). ADR 479 (this change) extends decision 13. None of them names a group in a policy.
- Current rule from `docs/adr/INDEX.md`: "this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369, 372, 388, 403, 470, 479".
- Conflict: none. The owner decided the question on 31 December 2026, and ADR 479 records the decision.

**ADR 470: A data role on the installation protects its group** (decision 1 is owner-tagged, 2026-11-13; decisions 2 and 3 are of the lead, 2026-12-23).

- Decision 1: "A group is protected when its reach holds a data action on the installation. The same role on one namespace does not protect the group."
- Decision 2: "A role that only reads does not protect (lead, 2026-12-23)."
- Decision 3: "A new data action protects by default (lead, 2026-12-23)."
- Consequence: "The rule is in the one function that each caller uses: the flag of the group page, the group claims at sign-in, the check of a token and of a trust rule."
- Changed by: none. Current rule from `docs/adr/INDEX.md`: "this ADR".
- Effect: this change keeps the protected-group rule of ADR 470. It adds a separate trust requirement for a policy reference and uses one reader in the same way.
- Conflict: none.

**ADR 479: A provider-managed group needs trust before a policy names it** (owner-tagged, decision of 31 December 2026).

- Decision 1: "A policy names a provider-managed group only with trust (owner, 2026-12-31)."
- Decision 2: "A reference does not stop ordinary sync (owner, 2026-12-31)."
- Decision 3: "Both orders need trust (owner, 2026-12-31)."
- Decision 4: "Trust loss and legacy references fail closed (owner, 2026-12-31)."
- Decision 5: "Full sync keeps its safeguards (owner, 2026-12-31)."
- Decision 6: "The rule has one reader."
- Changed by: none. Current rule from `docs/adr/INDEX.md`: "this ADR".
- Conflict: none. This change applies ADR 479.

**ADR 332: SAML starts at the service provider, and group claims map by rule** (owner-tagged).

- Decision 8: "The rules are a sensitive setting (owner, 2026-11-07)."
- Changed by: ADR 376 changes decision 9. Current rule from `docs/adr/INDEX.md`: "this ADR, with ADR 376".
- Effect: a person who writes a mapping needs a fresh authentication. This change gives the list of policies that name the group on the read of the group and on the trust write, with unreadable objects hidden.
- Conflict: none.

## Open questions

Open questions: none

Questions considered and answered:

- Does the save of a policy that names an untrusted provider-managed group fail or warn? It fails before activation. The refusal names the needed action and shows the synchronized member count to authorized admins. The owner decided on 31 December 2026.
- Does a reference stop directory sync? No. The protected state of the group does not change. A namespace administrator must not be able to stop global sync by naming a group in a policy. The owner decided on 31 December 2026.
- Does the order of the policy and the provider additions matter? Both orders need trust. A provider-managed group needs trust before the policy save. A local group that controls a policy needs trust before provider additions. The owner decided on 31 December 2026.
- What happens on trust loss or a legacy untrusted reference? The server prevents new synchronized authority, flags existing provider memberships for review, and fails closed the affected policy decisions. It does not drop a deny rule. Removals continue with an audit entry. The owner decided on 31 December 2026.
- Can the members that the provider added before stay? Yes. They stay and the server flags them for review. The owner decided on 31 December 2026.
- Does full sync change? No. ADR 70 decision 17 keeps its safeguards. Full sync counts as trust for each group. The owner decided on 31 December 2026.
- Does a removal by a claim that lifts a limit stop? No. A refusal keeps the rights of a person who left the team. The removal runs, and its audit entry names the policy. The owner decided on 31 December 2026.
