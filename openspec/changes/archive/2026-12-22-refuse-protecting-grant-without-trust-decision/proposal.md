---
version: 1
---

Issue: #610.

## Why

**Persona: site administrator.** A grant that makes a group protected while the group has members from the identity provider must decide the trust of the group in the same request. No check enforces this on main.

The user path this change must make work:

1. **API.** The administrator grants protection to a group that has identity provider members and sets the trust decision in the same request.
2. **Docs page.** The administrator reads the refusal text.
3. **E2e.** The suite drives a refused and an allowed grant.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The grant needs a decision. | 400 with `access.trust-decision-required`. The text names the group and the field `trustIdentityProvider`. The server stores nothing. | `POST /api/server/grants` with `trustIdentityProvider` as `true` or `false` |
| The caller may not change the trust. | 403. For the action, the text names `server:manage-sign-in`. For the reach, the text names the group, and the audit entry names the missing actions. | `GET /api/dustpan/v1/principals/{id}/access-review` |

Evidence for the claims above:

- The grant service has no such record or check. Proof: pkg/access/service.go (Service.Grant)

## What Changes

- `POST /api/server/grants` and `POST /api/server/principals/{principal}/grants` take the optional field `trustIdentityProvider`, `true` or `false`.
- The server refuses a grant that makes a group protected without the field when the group has a member that an identity provider manages. A suspended member counts.
- The server also refuses a grant without the field when the group is protected after the grant and is trusted already. A person made that decision for a smaller reach.
- The grant and the decision commit in one transaction, with one audit entry for each.
- A decision that changes the trust needs what the trust route needs: a fresh step, `server:manage-sign-in` and a reach that covers the group with the new grant.

Depends on the change let-group-trust-identity-provider.

Not in this change: growth with no grant to the group. A change of a custom role, and a grant to a service principal that the group acts as, can also widen a group. The owner decision below keeps that growth and flags it. Issue #609 holds the flag.

## Usability

- The refusal names the group, the field and its two values.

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
