---
version: 1
---

Issue: #609, #610.

## Why

**Persona: site administrator.** A service principal can join a protected
group after a person gets the right to make its tokens. The person must
not use that right to prove cover of the group.

## What changes

1. A signed-in issuer makes or rotates a service token through the existing
   installation API. The server checks each protected group of the recipient.
2. On refusal the server returns `403` and `token.outside-reach`, names the
   group and the missing actions on readable objects, and audits the refusal.
   No token changes. Read `GET /api/server/principals/{id}/access-review`.
3. The guide explains the check. The end-to-end test uses the installation
   API with a fresh session. A personal access token cannot give a fresh sign-in.

## What main already does

- `pkg/access/service.go` checks the granter. The archived change
  `check-reach-when-grant-membership` also checks a member add in the write.
- `pkg/accesstoken/scope.go` checks the full reach for an installation grant
  alone. A grant on the principal skips that comparison. The account
  administrator description already states the reach limit.
- `pkg/access/reach.go` follows a principal grant into the recipient. This
  makes an ordinary comparison with its groups circular.

## Usability

The refusal names the protected group ID and the principal ID. It keeps
the existing limit on the objects that the message can show.

## Owner decisions that apply

The project owner approved this decision on 13 Nov 2026 ("these are all approved as written"). It binds this change. It is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P18)**, Item 16: "Q2 (g) keep growth and flag each widened edge until a covering person acknowledges or revokes it; Q10 (iii) both: protect such groups and flag."

## ADR check

**ADR 70, decisions 1, 2, 22 and 32.** Decision 22 says "A credential issue
to a principal in a protected group is a protected action." Decision 1
defines reach. Decision 2 limits the installation right. The row for
ADR 67 decision 3 in decision 32 exempts a principal grant from that
full comparison. It does not exempt the protected groups of the recipient.
The approved refinement in the design removes paths through the recipient
only for the group comparison. Conflict: none.

## Open questions

none

The recipient determines the groups. The issuer must cover each one
independently of the right under test. Self-issue keeps the full reach.
