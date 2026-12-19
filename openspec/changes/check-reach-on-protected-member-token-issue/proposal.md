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
   No token changes. Read `GET /api/dustpan/v1/principals/{id}/access-review`.
3. The guide explains the check. The end-to-end test uses the installation
   API with a fresh session. A personal access token cannot give a fresh sign-in.
4. A create or an update of a trust rule runs the same check for the
   principal of the rule, before the write and in the write transaction.
   A rule gives the tokens of its principal through the exchange, so a
   holder on the principal alone must not get them through a rule when the
   token route refuses them.

Separate fix in this change: the reach comparison of a token issue now
ignores an expired grant of `principal:manage-tokens` on the principal
(`tokenHolds`). Before, such a grant still exempted the caller from the
comparison with the full reach of the principal.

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
- **Owner decision, 18 Dec 2026**: on any path that gives a credential for
  principal P, the reach of the issuer must cover the reach of each
  protected group that P belongs to, for every issuer, including a holder
  of `principal:manage-tokens` on P alone. For this comparison only, the
  reach of the issuer excludes every path through P. Self-issue applies no
  exclusion. A failed read of protection refuses. A refusal names the group
  and the missing actions, and is audited. This covers trust rules and
  supersedes the earlier design text "Do not change trust rules".

## ADR check

**ADR 70, decisions 1, 2, 10, 22 and 32.** Decision 22 says "A credential issue
to a principal in a protected group is a protected action." Decision 10
says "The author of a trust rule has an act-as edge", so a trust rule
write is a credential issue to its principal. Decision 1
defines reach. Decision 2 limits the installation right. The row for
ADR 67 decision 3 in decision 32 exempts a principal grant from that
full comparison. It does not exempt the protected groups of the recipient.
The approved refinement in the design removes paths through the recipient
only for the group comparison. Conflict: none.

## Open questions

none

The recipient determines the groups. The issuer must cover each one
independently of the right under test. Self-issue keeps the full reach.
