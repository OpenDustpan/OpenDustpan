---
version: 1
---

Issue: #609, #610.

## Why

**Persona: site administrator.** A group member may gain reach when the reach of a target principal grows after the grant. The owner decided to keep growth and flag each widened edge until a covering person acknowledges or revokes it. No flag record exists on main.

The user path this change must make work:

1. **API.** A covering person lists the flagged act-as edges.
2. **API.** The person acknowledges or revokes a flagged edge.
3. **Docs page.** The person reads how a flag starts and ends.
4. **E2e.** The suite widens a target reach and drives the flag, the acknowledge and the revoke.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The request is refused. | 403 or 400 with text that names the target and the missing item. The server stores nothing. | `GET /api/dustpan/v1/principals/{id}/access-review` |

Evidence for the claims above:

- The grant service has no such record or check. Proof: pkg/access/service.go (Service.Grant)

## What Changes

- A flag record with a stable ID for each act-as edge whose target reach grew past the approved reach.
- The action names flag-edge:acknowledge and flag-edge:revoke, and the edge ID form.
- The routes to list, acknowledge and revoke a flag.
- A flag ends when a covering person acknowledges or revokes the edge.

Depends on the open change check-reach-when-grant-membership.

## Usability

- A refusal names the target and the missing actions.

## What main already does

- The grant service checks cover before the write. (`pkg/access/service.go:354 (Service.Grant)`)

## Owner decisions that apply

The project owner approved this decision on 13 Nov 2026 ("these are all approved as written"). It binds this change. It is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P18)**, Item 16: "Q2 (g) keep growth and flag each widened edge until a covering person acknowledges or revokes it; Q10 (iii) both: protect such groups and flag."

## ADR check

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 16, 22 (current).
- Quote: "A grant that makes a group protected while the group has members from the identity provider fails, unless the same request decides the trust of the group (decision 16)."
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which ADR decides the trust decision field? ADR 70 decisions 22 and 16, accepted.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs.
