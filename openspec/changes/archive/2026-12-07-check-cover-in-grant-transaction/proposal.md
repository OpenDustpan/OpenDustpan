---
version: 5
---

Issue: #609

## Why

**Persona: site administrator.** A site administrator gives token rights on a service principal to a person or to a group. The server checks cover at the time of the grant, before the write. The check reads the reach before the write transaction, so a revoke that commits between the read and the write can leave a grant without cover. This change closes that gap for the grant. The member add and the lock order of the other writers of a reach input are in the change check-reach-when-grant-membership, which depends on this change.

The user path this change must make work:

1. **API.** The site administrator grants a role with principal:manage-tokens on a service principal, to a principal or to a group. The server checks cover before the write transaction and again inside it.
2. **Docs page and e2e.** The refusal text on the page about principals and groups, and the e2e step for a refused grant, are in the change store-approved-reach-of-grant, which depends on this change through check-reach-when-grant-membership.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A grant is refused because the caller reach does not cover the target reach at the time of the write. | 403 with text that names the target principal and the missing actions. The server stores no grant. | `GET /api/server/principals/{id}/access-review` |

Evidence for the claims above:

- The grant service reads the reach before the write. Proof: pkg/access/service.go (Service.checkPrincipalReach)
- The store method of a grant runs a check callback in its write transaction. Proof: pkg/access/access.go (GrantCheck)

## What Changes

Main already checks cover inside the write transaction of a grant, through the reads of that transaction only (commit f321f4162). This change adds the one part that is still missing: the proof type of design decision 1.

- Add the unexported type `coverProof` and its constructor `newCoverProof` in the NEW file pkg/access/cover.go. The constructor compares the reach of the caller with the reach of the target. It returns a proof only when the reach of the caller covers the reach of the target. Otherwise it returns no proof and the missing actions, or an error.
- The cover check before the write transaction and the cover check inside it get their result only from `newCoverProof`. No other code of pkg/access compares two reaches. A check that gets no proof refuses the grant.
- The proof keeps the sorted set of action and object pairs of the target that it approved, so that the changes check-reach-when-grant-membership and store-approved-reach-of-grant can use it.

Out of scope:

- The member add, its store contract and the lock order of the writers of collections, of the lifecycle of a unit and of namespace principals. The change check-reach-when-grant-membership has them.
- The record of the approved reach with each grant, its backup and its place in the access review export. The change store-approved-reach-of-grant has them.
- The flag of a grown edge, its routes and its end rule. The change flag-widened-act-as-edges has them.
- The cover check outside the write transaction, the cover check inside it, the interface ReachReads and its two adapters, and the description of account-administrator. Main has all of them.

## Usability

Where the path still costs the person time or surprises them:

- A refused grant names the target and the missing actions, and does not show the full reach sets.

## What main already does

Each fact names its file, line and function on main (fb0ff9a). The change specifies only the difference.

- The grant service refuses a grant of a delegation role on a service principal when the reach does not cover, before the write. (`pkg/access/service.go:1725 (Service.checkPrincipalReach)`)
- The service calls that check from the grant before the write transaction. (`pkg/access/service.go:380 (Service.Grant)`) A second caller checks the grants of a group the same way. (`pkg/access/service.go:1009`)
- The check compares the two reaches with `Reach.Missing`, and this is the only call of `Reach.Missing` in the code of pkg/access that is not a test. (`pkg/access/service.go:1777 (Service.missingReachActions)`)
- The grant check that runs inside the write transaction calls the same check on a copy of the service. (`pkg/access/check.go:308 (Service.grantCheck)`)
- That copy reads the grants, the roles, the callers, the principals, the units and the collections only through the reads of the transaction, when the reads implement `ReachReads`. When they do not, each reach port refuses, and the grant is refused. (`pkg/access/check.go:218 (Service.within)`)
- The interface `ReachReads` holds the grant reads and the reads of a principal by ID and by subject, of the principals of a namespace, of units, of a collection, of the collection of a unit and of the ID of a unit. (`pkg/access/check.go:21 (ReachReads)`)
- The reads of a write transaction of each SQL store implement `ReachReads`, with a compile-time assertion. (`internal/store/postgres/access.go:62 (grantReads)`, `internal/store/sqlite/access.go:65 (grantReads)`)
- Tests guard the check inside the transaction: TestGrantCoverRefusesDirect, TestGrantCoverChangeBetweenChecksDirect, TestGrantCoverRefusesGroup, TestGrantCoverChangeBetweenChecksGroup, TestGrantCoverReadsNoPoolPortInWriteTransaction and TestGrantCoverRefusesWhenReadsLackReach. (`pkg/access/cover_grant_test.go`)
- Main has no type `coverProof` and no function `newCoverProof`. (`grep -rn coverProof pkg/access/` prints nothing.)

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
- Effect: Decision 3 is checked at grant, before and now also inside the write transaction. The member add is in the change check-reach-when-grant-membership.
- Conflict: none.

**ADR 407: RFC answers of 2026-12-05** (owner, 2026-12-05). Another pull request writes this ADR now. It is not on main yet, so this check gives the decisions in short form and quotes no line.

- Decision that applies: Q19-1.
- Q19-1: custom roles have two homes. A namespace administrator with `namespace:manage-roles` makes namespace roles. A namespace role holds only actions on objects inside its namespace. An installation role needs `installation:manage-roles`.
- Effect: the cover check reads the actions of each role of a grant, a namespace role and an installation role alike, inside the write transaction. A namespace role adds no new path around the check. This change makes no role and adds no action.
- Conflict: none. ADR 52 decision 7 (custom roles) stays; ADR 407 says who makes them and where they hold.

## Open questions

none

Questions considered and answered:

- Who makes custom roles, and does the cover check treat a namespace role differently? ADR 407 (Q19-1, owner, 2026-12-05) answers who makes them. The cover check reads the actions of the role through the reads of the transaction, whatever the home of the role. The change that makes namespace roles owns their routes and their guards.
- Must the cover check run in the write transaction? Yes. A check that reads the reach outside the transaction lets a concurrent revoke pass the check (ADR 70 decision 3). Main does it since commit f321f4162.
- Does the check before the transaction stay? Yes. It is a defense-in-depth layer: it refuses before the write takes a lock, and it does not rely on the check in the transaction.
- Must the check inside the transaction read through the transaction? Yes. A read through a pool port sees no snapshot of the transaction. On PostgreSQL, concurrent delegation grants can also use all connections of the pool while one of them holds the lock of the scope @server and waits for a pool connection, until the context ends. The Claude security review of the first implementation found this.
- Can a port of the reach inside the transaction be nil? No. A nil `Units` or `Collections` port drops the grants on units and collections from both reaches, so the reach of the target can look smaller than it is and the check can pass. Each port reads through the transaction, or returns an error.
- Why is the grant a separate change from the member add? The grant path needs no store signature change: the store method of a grant already runs a `GrantCheck` callback in its transaction. The member add needs a new store contract with many callers. The grant path can land alone.

Split from the change check-reach-when-grant-membership (version 9) by the PM. The quotes, paths and ADR citations are copied from that change.

Version 2 (PM): the check inside the transaction reads only through the reads of the transaction (tasks 2.2 to 2.4), and a test fails when it touches a pool port (task 1.2). The store change of task 2.4 is allowed by name.

Version 4 (PM, 2026-12-06): commit f321f4162 put the check inside the transaction, ReachReads and its two adapters on main. Tasks 1.1 to 2.5 of version 3 are done there, with other test names. This version marks them done and keeps only the proof type of design decision 1.
