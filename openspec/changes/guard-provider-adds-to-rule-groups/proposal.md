# Guard the adds of an identity provider to a group that a rule names

## Why

**Persona: site administrator.** They connect an identity provider and want the
approvers of a team to come from a group of that provider. This is a normal use.
They want one person with the right to do so to agree to it, and they want to
see what the agreement allows.

An approval rule, an approval default, a gate or an access limit can name a
group. A new member of that group can then approve, or can pass a gate or a
limit. When a person adds a member to such a group, the server asks for a site
administrator. When a group claim at sign-in adds the member, the server does
not make this check.

No route writes a group mapping today, so no installation gets this state
through the API. The change must have its answer before the mapping routes
(#621) or SCIM (`openspec/changes/scim`) land.

### Evidence

A temporary e2e test on SQLite with the LDAP test directory, on the head of
#6111, gave these answers. The test seeded the mapping in the store.

| Step | Answer |
| --- | --- |
| A person with `admin` on one namespace saves an approval rule. The rule names a group that a mapping fills. | `200`. The answer does not name the provider. |
| The same person reads the group. | `403`, `server:read-principals` is missing. |
| A person with `server:manage-groups` adds a member to the group by hand. | `403`, `only a site administrator can add a member`. |
| The directory adds a person to its group, and this person signs in. | The person is a member of the approver group. |

The claim path has no such check. This command finds no line on main:

```text
$ rg -n "LimitLiftedBy|limitgroups" internal/store/groupclaims pkg/principal
$
```

### User path

1. A namespace administrator saves an approval rule that names the group
   `platform`. The answer says that the identity provider adds no member to
   `platform` until a person trusts the group, and gives the number of members
   that the provider added before.
2. A person joins the team in the directory and signs in. The sign-in works. The
   person is not in `platform`. The audit log has one entry
   `group-claim:refuse-member` that names the approval rule.
3. The site administrator reads the group. The answer lists the rule and says
   that it stops the provider. The guide names the one command:
   `PUT /api/server/groups/{id}/trust`.
4. The site administrator sets the trust. The answer lists each rule, gate and
   limit that the provider can now add people to.
5. The person signs in again and is a member.

The error of step 4 for a caller without the right stays `403`, as the trust
route gives it today.

## What Changes

- A group claim adds no member to a group when an add by hand needs a site
  administrator because of an approval rule, an approval default, a gate or an
  access limit. A group that is trusted from the identity provider accepts the
  add.
- The server refuses the add when it cannot read the rules.
- Members that the group has already stay members.
- A removal by a claim still runs, also when it can lift an access limit or a
  gate. The audit entry of the removal then names the limit or the gate.
- The save of a rule, a default, a gate or a limit answers with the groups that
  the provider cannot fill, and the number of members that it added before.
- The write of the trust answers with the rules that name the group. The read of
  a group shows them too.
- Full sync keeps its meaning: with full sync on, the provider is trusted for
  each group, and this check refuses nothing.
- SCIM gets the same check, because it uses the same membership function.

Not in this change: the mapping routes, SCIM and the full sync setting.

## Capabilities

### Modified Capabilities

- `idp-membership`: the check of the add, the entry of the removal and the
  answer of the trust.
- `gate-configuration`: the answer of a save that names a group.

## ADR check

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (the project owner decided D1 to D8. Decisions 12 to 22 are D7).

- Decision 13: "A group is protected when its reach holds a sensitive action that is not confined to one namespace."
- Decision 14: "The identity provider cannot add a member to a protected group. The server refuses the add."
- Decision 16: "A person can set a group, protected or not, to "trusted from the identity provider". Then decision 14 does not apply to the group."
- Decision 17: "The identity provider is then trusted for every group, and each removal is final."
- Decision 18: "One rule for SCIM and for sign-in claims."
- Changed by, for these decisions: ADR 142 and ADR 354 (decision 13), ADR 222 and ADR 227 (decisions 16 and 17), ADR 332 (decisions 14 and 16). None of them names a group in a rule, a gate or a limit.
- Effect: the set of groups that a provider cannot fill becomes larger than decision 13 says. A group that a rule names can hold no sensitive action.
- **Conflict: yes, until the owner decides question 1.**

**ADR 332: SAML starts at the service provider, and group claims map by rule** (owner-tagged).

- Decision 8: "The rules are a sensitive setting (owner, 2026-11-07)."
- Effect: a person who writes a mapping needs a fresh authentication. That person does not see today which rules name the group. This change gives that list on the read of the group.
- Conflict: none.

## Open questions

1. **A group that an approval rule, a gate or an access limit names gets no
   member from the identity provider, until a person trusts the group: yes or
   no?** Decides: the project owner. No code starts before the answer.
   - Yes (recommended by the lead): the order of the two steps does not matter,
     and the trust is the agreement. Cost: a namespace administrator who names a
     group in a rule stops new members from the provider for the whole
     installation, until somebody sets the trust.
   - No: the provider fills the group, and a namespace administrator can make a
     group of the provider an approver group with no site administrator. The
     answers of the save and of the trust can still show it.
   - Another way to the same goal: the save needs a site administrator, or a
     trusted group. The provider keeps filling the group. A namespace
     administrator then needs help for each such group.

Questions considered and answered (lead, 2026-12-23):

- Does a removal by a claim that lifts a limit get a refusal? No. A refusal
  keeps the rights of a person who left the team. The removal runs, and its
  entry names the limit.
- Do the members that the provider added before stay? Yes. The answer of the
  save gives their number.
- Does full sync change? No. Decision 17 of ADR 70 stays as it is.
