Issue: #2991.

Short form: an RFC only. No product code, no spec delta.

## Problem

**Persona: platform engineer.** A platform engineer subscribes a chat sink to
the notifications of one workspace, `opentofu:shop/network`. A colleague
renames the workspace. The subscription stops with no message. If the
colleague deletes the workspace and makes a new one with the same name, the
new workspace gets the subscription. The owner decided the rule (ADR 362
decision 1, ADR 391 decision 2): a name never decides a match. The stored form
of the filter, and the place of name patterns such as `opentofu:shop/*`, are
not decided.

## Evidence

- `notify.Filter.Objects` is a list of text entries, matched against
  `Notification.Object` by text: (read only) `pkg/notify/route.go`.
- The scope of each notification row is already the namespace ID:
  (read only) `pkg/notify/scope.go`, and `notify.Route` and
  `notify.Reader.CanRead` compare IDs. So the scope part of the issue needs no
  change. The RFC records this with the line references.
- ADR 362 "Not decided here" and ADR 391 "Not decided here" ask for an ADR or
  an RFC for this form.

## Fix boundary

Add `docs/rfc/0146-the-stored-form-of-a-notification-filter.md` with status
`draft`, and its row in `docs/rfc/README.md`. No code, no ADR, no spec.

## Check

`make docs-lint` passes.

## ADR check

- ADR 15: an open question goes in an RFC. This change writes an RFC and no
  ADR. Not owner-tagged.
- ADR 362 decision 1 and ADR 391 decision 2 (owner): the RFC applies them and
  does not decide them again. Options that need an exemption say so and leave
  the decision to the owner.
- ADR 145 decision 14: the RFC names the words that each option would change.
  This change edits no ADR.

## Open questions

none

The questions below apply to this change only. Considered: (1) the form itself: open, and recorded as
the open questions of the RFC, which the owner decides; (2) a code change for
the scope: not necessary, the scope is the namespace ID on main; (3) the RFC
number: 146 is free on main and in the open pull requests.
