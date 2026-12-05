---
version: 1
---

Issue: #609, #610.

## Why

**Persona: site administrator.** A site administrator gives token rights on a service principal to a person or to a group. The server checks cover at the time of the grant, but it stores no record of the reach that the granter approved, so no later check can tell that an edge grew. This change stores the approved reach with each grant and shows it in the access review export. The flag of a grown edge is in the change flag-widened-act-as-edges, which reads this record.

Depends on the open change check-reach-when-grant-membership, and on a mechanical preflight that adds the field `ApprovedReach` to `access.Grant` (`access.Grant` literals are in 78 files).

The user path this change must make work:

1. **API.** The site administrator grants a role with principal:manage-tokens on a service principal, to a principal or to a group. The server stores the approved reach with the grant, in the write transaction of the grant.
2. **API.** The administrator reads the approved reach of a grant in the access review export.
3. **Backup.** The operator makes a backup and restores it. The restored grant has the same approved reach.
4. **Docs page.** The administrator reads the page about principals and groups and finds the approved reach.
5. **E2e.** The suite makes a grant and reads its approved reach.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A backup file has a grants row with no approved reach. | The restore refuses the file with the existing text of a row with the wrong number of members, and restores nothing. | `opendustpan backup` on the source installation, then restore the new backup |

Evidence for the claims above:

- The grant service checks cover with a reach that it computes for the grant. Proof: pkg/access/service.go (Service.checkPrincipalReach)
- The backup reader refuses a row with the wrong number of members. Proof: pkg/backup/portable_read.go

## What Changes

- The grant stores the approved reach as a sorted set of action and object pairs, from the cover proof of the change check-reach-when-grant-membership, in the write transaction of the grant. A grant of a role with no delegation action stores the empty set.
- The grants rows that the store tests build by hand get the key approved_reach with the empty text (the backup stage refuses a row of 14 members).
- The backup and the restore carry the column.
- The access review export lists the approved reach of each grant.

Out of scope:

- The cover check in the write transaction and the lock order. The change check-reach-when-grant-membership has them.
- The flag of a grown edge, its routes and its end rule. The change flag-widened-act-as-edges has them.

## Usability

Where the path still costs the person time or surprises them:

- The approved reach is a list of pairs. The access review export shows it sorted, so two reviews of the same grant are the same text.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The grant service refuses a grant of a delegation role on a service principal when the reach does not cover, before the write. (`pkg/access/service.go:1687 (Service.checkPrincipalReach)`)
- The service calls that check from the grant. (`pkg/access/service.go:354 (Service.Grant)`)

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
- Effect: The granter action stays as the first check. The approval of the granter at grant time bounds the edge, and this change stores that approval with the grant (Owner decision, 13 Nov 2026, queue P18).
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 1 (current), 2 (current), 3 (current).
- Changed by: ADR 142 changes decision 26; ADR 142 extends decision 13; ADR 210 changes; ADR 216 changes decisions 11, 23, 24 and 28; ADR 222 extends decisions 16, 17 and 23; ADR 227 extends decisions 16, 17 and 23; ADR 245 changes decisions 26 and 27; ADR 306 changes decisions 24, 25 and 26; ADR 306 extends decision 21; ADR 320 extends decision 12; ADR 321 extends decision 19; ADR 332 extends decisions 12, 14, 16 and 22; ADR 354 changes decision 13; ADR 369 changes decision 9. Chain to the end: ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 149, ADR 297, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 301, ADR 339, ADR 295, ADR 370, ADR 333.
- Current rule: this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369.
- Quote: "Reach and act-as edges. The reach of a principal is the set of actions on objects that the principal can do."
- Quote: "A grant of an act-as right needs the reach of its target."
- Effect: The approved reach is the record that later changes compare with. The check of decision 3 is in the change check-reach-when-grant-membership.
- Conflict: none.

## Open questions

- Which approved reach do the grants store that the server writes outside `Service.Grant`, with no cover proof? The paths are the first administrator (internal/store/sqlite/firstadmin.go:331, internal/store/postgres/firstadmin.go:325), the temporary site administrator (pkg/accesstoken/host.go:181) and the demo users (internal/localusersvc/demo.go:270). Options: (a) the full reach, with the reason "server bootstrap"; (b) the empty set; (c) the reach computed from the role in the write transaction. Product manager lean: (c). This is a security question, so there is no provisional decision. It blocks task 2.1b only. The other tasks can go ahead.

Questions considered and answered:

- What does the edge store as approved reach? A sorted set of action and object pairs of the target at approval time. A later check is a subset test.
- What do grants made before this change hold? No tag shipped, so no grant exists to convert. The column has the empty text as its default in both baselines.

Split from check-reach-when-grant-membership, which keeps the cover check and the lock order.
