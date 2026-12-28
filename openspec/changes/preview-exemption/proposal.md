# Limit an exemption to one preview rule

Related to #4843. This follows [operation-preview](../operation-preview/proposal.md).
It restores the exemption cases of 8e4836437 after #5672 split the work.

## Why

A maintainer wants to explain why a preview can omit one extra approval.
The creator must give a reason and select an end date or explicit no expiry.
The first step checks the decision in memory. It exposes no user path.
Run `go test ./internal/previewexemption` to check the cases.

## What changes

Keep the parent mode, settings and consent decisions intact. Produce one
decision record per check. Calculate when a notice or lapse record is due.
The [owner answer](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871897075)
completes [RFC 145 question 4](../../../docs/rfc/0145-one-environment-per-operation.md).
The API and audit must show the reason with the principal, rule, creator,
creation time and expiry. Show no expiry prominently in the API and form.
Suggest a date in the form. Send advance notice and record each lapse.
See [tasks](tasks.md) for all work that remains before use.

## ADR check

- ADR 418 decisions 2 and 4 (owner). "A preview never authorizes an apply."
  "Allow a trusted policy to exempt a named class of users from its own extra approval."
  "Record the principal, rule and reason." "Keep all independent requirements."
  "An exemption grants no right to sign one's own review."
  Changed by ADR 438 on decision 5. Current rule is this ADR with ADR 438.
- ADR 438 decision 3 (owner). "The rules for gates and approvals still come only from the trusted source."
  No later change. Current rule is this ADR.
- ADR 413 decision 2 (owner). "An unflagged entry previews an untrusted ref only after a preview approval."
  Changed by ADR 418 decision 2. Current rule is this ADR with ADR 418.

## Decisions behind the scope

The owner answer above settles the lifetime and record fields. The parent
assigns exemptions to a separate change. The [design](design.md) records
the agent choices for ambiguous identities and the notice interval.

## Open questions

none
