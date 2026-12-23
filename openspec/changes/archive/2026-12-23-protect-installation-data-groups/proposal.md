---
version: 1
---

Issue: #2924.

## Why

**Persona: site administrator.** A site administrator gives a group `admin` or `writer` on the installation. The group then writes each state of each namespace. The group page says `protected: false`, so the identity provider can add a person to the group with no decision of an administrator.

The user path:

1. **API.** Give the group a data role with `POST /api/server/grants`. Read the group with `GET /api/server/groups/{id}`: `protected` is `true`, and `protectedBy` names the grant.
2. **Sign-in.** A group claim names the group. The server adds no membership and writes `group-claim:refuse-member`.
3. **API.** To let the identity provider fill the group, set its trust with `PUT /api/server/groups/{id}/trust`.
4. **Docs page.** `docs/guides/principals-and-groups.md` says which roles protect a group, and what to do with a group that the identity provider already fills.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A token or a trust rule for a member of the group | `403` `token.outside-reach` with the group and the missing actions | `GET /api/dustpan/v1/principals/{id}/access-review` |

### Evidence

`Reach.protected` in `pkg/access/reach.go` is the one function behind the flag, the group claims and the token check. On main at cba4e625 it counts `IsSensitive` only, and no data action is sensitive. The new conformance rows fail there: "the group holds unit:write on the installation: protected = false, want true".

## What Changes

- A data action on the installation protects a group, except the data actions of the roles `viewer` and `auditor`.
- A new data action protects by default. A conformance test fails until somebody decides about it.
- `protectedBy` names a sensitive action before a data action when one grant gives both.
- The guides, the catalog of code rules, the glossary and ADR 469 state the rule.

What happens to a group that the identity provider already fills: nobody is removed. The next add is refused, and a removal by the identity provider suspends the membership. The group page names the grant that is the cause. The trust of the group lets the identity provider fill it again.

Out of scope: the SCIM routes, and the refusal of a protecting grant that has no trust decision (change `refuse-protecting-grant-without-trust-decision`).

## Owner decisions that apply

- **Owner decision, 13 Nov 2026 (queue P21)**, Item 19: #2924 installation-wide data role and protected groups: "(a) such a group is protected. Reason: write access to every state is the highest-impact power; cloud providers keep org-wide write roles out of automatic group sync. ADR 70 d13 (owner) read broadly; text waits."

Decided by the lead on 23 December 2026, as a reading of that decision: a role that only reads (`viewer`, `auditor`) does not protect a group, and `unit:read-secrets` protects.

## Usability

- The guide has one table with each built-in data role and its effect.
- `protectedBy` gives the grant ID, so the administrator can revoke the cause with one call.

## ADR check

- ADR 70 decision 13: "A group is protected when its reach holds a sensitive action that is not confined to one namespace." The owner reads it broadly. ADR 469 records this. ADR 142 and ADR 354 change other parts of decision 13: one more sensitive action, and the word "delegation".
- ADR 70 decisions 14, 16, 20 and 22: unchanged. They apply to more groups.
- ADR 404 decision 1: "A group holds only principals". A grant through a parent group cannot exist, so no scenario covers it.

No conflict with an owner-tagged ADR.

## Open questions

none

- Whether a role that only reads protects a group: the lead decided no, see "Owner decisions that apply".
- Whether the set of sensitive actions grows: no. It also decides which roles an agent can hold (`access.IsSensitive`).
