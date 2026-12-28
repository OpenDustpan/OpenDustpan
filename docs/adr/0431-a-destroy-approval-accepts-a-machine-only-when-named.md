# 431. A destroy approval accepts a machine only when the requirement names it

Status: accepted · 2026-12-19. Records a decision of the project owner of 19 December 2026 on question 6 of [RFC 134](../rfc/0134-machine-approvers-for-job-approvals.md).

Changed by:

- ADR 435 extends decision 2: the list, the conditions and the marks of a machine approval.

Changes:

- Changes ADR 385 decision 2: with `freshAuthEnabled` off, an access token approves a `destroy` only when the approval requirement names its principal by stable ID. The sentence "an access token that holds the grant may approve a `destroy`" does not apply now.

## Context

ADR 385 decision 2 says: "With the setting off, an access token that holds
the grant may approve a `destroy` (owner, 2026-11-15)." So, with
`freshAuthEnabled` off, any access token that holds the approve action fills
a `destroy` approval.

RFC 134 records owner decision 7 of 20 November 2026: a service principal,
or the access token of a person, may approve a job only when the approval
rule names it by stable ID. "A group, or the action `job:approve` alone,
does not count." Question 6 of RFC 134 asks if the `destroy` sentence of
ADR 385 stays, or if the same narrowing applies to it.

The project owner answered on 19 December 2026, in a voice call:

```text
"I think it should behave the same way. Everything should only accept a
bot that's named explicitly."
```

On a migration:

```text
"Also, there's no migration to do. We don't have any tags or users yet.
You can break it."
```

This ADR records question 6 only. The other questions of RFC 134 stay open
in the RFC. The ADR of RFC 134 records them.

## Decision

1. **A `destroy` approval accepts a non-person principal only when the
   requirement names it (owner, 2026-12-19).** A service principal, or the
   access token of a person, fills a `destroy` approval only when the
   approval requirement names that principal by its stable ID. A group, a
   role and the approve action alone do not name it. The exception of
   ADR 385 decision 2 for any access token that holds the grant ends.
2. **Every approval has the same rule (owner, 2026-12-19).** No approval
   accepts a non-person principal that the requirement does not name by
   stable ID.
3. **No migration (owner, 2026-12-19).** No tag shipped the old rule,
   and no installation uses it. The change has no data conversion, no
   release note and no notice period.
4. **The refusal names the fix (PM).** A refused approval of an access
   token that the requirement does not name gives the error of the server
   and a denial entry in the audit log. The error names the requirement and
   says that the principal must be added to it by stable ID.

## Consequences

- ADR 385 gets a "Changed by" item for this ADR.
- RFC 134 question 6 has its answer. The ADR of RFC 134 uses this rule for
  the `destroy` sentence and does not repeat the decision.
- The setting `freshAuthEnabled` still decides only the fresh step. With
  the setting on, ADR 385 decision 3 applies: an access token never gives a
  fresh authentication.
