---
version: 9
---

Issue: #609, #610.

## Why

**Persona: site administrator.** A site administrator gives token rights on a service principal to a person or to a group. The server checks cover at the time of the grant and at the member add, before the write. Two gaps remain. The check reads the reach before the write transaction, so a revoke that commits between the read and the write can leave a grant without cover. This change closes that gap. The record of the approved reach, the flag of a grown edge and the token issue check are in separate changes that depend on this one.

The user path this change must make work:

1. **API.** The site administrator grants a role with principal:manage-tokens on a service principal, to a principal or to a group. The server checks cover before the write transaction and again inside it.
2. **API.** The administrator adds a member to a group that holds such a grant. The server checks cover inside the write transaction for each service principal that the group can act as.
3. **Docs page and e2e.** The refusal text on the page about principals and groups, and the e2e steps for a refused grant and a refused member add, are in the change store-approved-reach-of-grant, which depends on this change.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A grant is refused because the caller reach does not cover the target reach at the time of the write. | 403 with text that names the target principal and the missing actions. The server stores no grant. | `GET /api/server/principals/{id}/access-review` |
| A member add is refused because the caller reach does not cover a target of the group at the time of the write. | 403 with text that names the target principal and the missing actions. The server adds no membership. | `GET /api/server/principals/{id}/access-review` |
| The context of a write ends while the write waits for the lock of the scope @server. | The existing error of the context. The server stores nothing and appends no entry. | repeat the same call |

Evidence for the claims above:

- The grant service reads the reach before the write. Proof: pkg/access/service.go (Service.checkPrincipalReach)
- The member add checks the reach of the group before the write. Proof: pkg/principal/service.go (Service.checkGroupReach)
- AddMember has many call sites, so a signature change touches the store suites. Proof: code fact: rg -n -F --glob '!*_test.go' 'AddMember' pkg internal cmd, 99 matches, first pkg/store/storetest/delegation.go:456

## What Changes

- The grant service keeps the cover check before the write transaction, and checks cover again inside the write transaction of a grant of a role with a delegation action on a service principal.
- The member add keeps the cover check before the write transaction, and checks cover again inside the write transaction for each service principal that the grants of the group reach.
- Each write that changes a reach input takes the advisory lock of the scope @server before the cover reads, in a fixed order. No retry and no new error exist. Both adapters run the same lock-wait conformance case.

Out of scope:

- The record of the approved reach with each grant, its backup and its place in the access review export. The change store-approved-reach-of-grant has them.
- The flag of a grown edge, its routes and its end rule. The change flag-widened-act-as-edges has them.
- The token issue check for a member of a protected group. The change check-reach-on-protected-member-token-issue has it.
- The trust decision on a protecting grant. The change refuse-protecting-grant-without-trust-decision has it.
- The cover check outside the write transaction and the description of account-administrator. Main has both.

## Usability

Where the path still costs the person time or surprises them:

- A refused change names the target and the missing actions, and does not show the full reach sets.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The grant service refuses a grant of a delegation role on a service principal when the reach does not cover, before the write. (`pkg/access/service.go:1687 (Service.checkPrincipalReach)`)
- The service calls that check from the grant. (`pkg/access/service.go:354 (Service.Grant)`)
- The member add checks the reach of every service principal that the grants of the group reach. (`pkg/access/service.go:953 (Service.CheckGroupReach)`)
- The principal service calls that check before the member add. (`pkg/principal/service.go:913 (Service.checkGroupReach)`)

## Owner decisions that apply

The project owner approved this decision on 13 Nov 2026 ("these are all approved as written"). It binds this change. It is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P18)**, Item 16: RFC 128 reach growth and token managers: "Q1 the granter's approval at grant time bounds the edge (ADR 67 d3 unchanged); Q2 (g) keep growth and flag each widened edge until a covering person acknowledges or revokes it; Q10 (iii) both: protect such groups and flag. The FOLLOWS answers as listed. Reason: AWS Access Analyzer, GCP Policy Analyzer; no surveyed product refuses growth. Owner-tagged ADRs touched: ADR 67 d3 (kept), ADR 70 d13 (extended by Q10; text waits)."

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 67: Who creates and administers a service principal** (not owner-tagged).

- Decisions that apply: 2 (changed), 4 (changed).
- Changed by: ADR 70 changes decisions 2, 3, 4 and 5; ADR 70 extends decision 6; ADR 210 changes; ADR 215 changes decision 7; ADR 369 extends decisions 1 and 6. Chain to the end: ADR 70, ADR 210, ADR 215, ADR 369, ADR 142, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 247, ADR 286, ADR 248, ADR 370, ADR 149, ADR 297, ADR 273, ADR 335, ADR 351, ADR 301, ADR 339, ADR 295, ADR 333.
- Current rule: this ADR, with ADR 70, 210, 215, 369.
- Quote: "**The right to make tokens for a service principal is a grant on that principal.**"
- Quote: "**Only a principal that can manage the access of a service principal can give the right to make its tokens.**"
- Effect: The granter action stays as the first check. The cover check runs again inside the write transaction. The approval of the granter at grant time bounds the edge (Owner decision, 13 Nov 2026, queue P18).
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 1 (current), 2 (current), 3 (current).
- Changed by: ADR 142 changes decision 26; ADR 142 extends decision 13; ADR 210 changes; ADR 216 changes decisions 11, 23, 24 and 28; ADR 222 extends decisions 16, 17 and 23; ADR 227 extends decisions 16, 17 and 23; ADR 245 changes decisions 26 and 27; ADR 306 changes decisions 24, 25 and 26; ADR 306 extends decision 21; ADR 320 extends decision 12; ADR 321 extends decision 19; ADR 332 extends decisions 12, 14, 16 and 22; ADR 354 changes decision 13; ADR 369 changes decision 9. Chain to the end: ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 149, ADR 297, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 301, ADR 339, ADR 295, ADR 370, ADR 333.
- Current rule: this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369.
- Quote: "Reach and act-as edges. The reach of a principal is the set of actions on objects that the principal can do."
- Quote: "A grant of an act-as right needs the reach of its target."
- Effect: Decision 3 is checked at grant and member add, before and now also inside the write transaction. The record of the approved reach is in the change store-approved-reach-of-grant.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Must the cover check run in the write transaction? Yes. The reads of the reach are not in the transaction on main, so a concurrent revoke can pass the check (ADR 70 decision 3).
- Does the check before the transaction stay? Yes. It is a defense-in-depth layer: it refuses before the write takes a lock, and it does not rely on the check in the transaction.
- What retry rule applies? None. The write waits for the existing exclusive lock of the scope @server under READ COMMITTED, as the host recovery of ADR 245 and the gap-free sequences of ADR 154 do, so the waiter reads the commit of the writer that held the lock. A serializable transaction is not used: its snapshot comes before the wait.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
