# 442. An hours approval is an object of its own, and an unknown state denies the step

Status: accepted · 2026-12-22. Records the decisions of the project owner of 19 December 2026 on the open questions of [RFC 142](../rfc/0142-the-match-and-the-stored-form-of-an-hours-approval.md)

Changes:

- Extends ADR 402 decision 3: the stored form, the deny on an unknown state and a use entry.

## Context

ADR 402 decision 3 adds the scope "allow for N hours" to the approvals of
Dusty. It sets the bounds, the match and the ends. Its "Consequences" leave
the stored form open: "The design of each change can keep an hours approval
as an approval rule of item 7 or as an approval object of its own."

RFC 142 asked three questions: the stored form, the answer to an unknown
state at the use check, and a separate audit entry for each use. The project
owner answered on 19 December 2026:

```text
"Yeah, I think it sounds good to me."
```

The answer accepts the recommendation for each of the three questions. On
22 December 2026 the lead directed that this ADR record the answers.

## Decision

1. **An approval object of its own (owner, 2026-12-19).** An hours approval
   is not an approval rule with an expiry. It stores the fields of RFC 142
   Proposal item 1, and only these. It has no field for an action family, a
   namespace-wide match or a pattern, so a wider match cannot be stored.
2. **An unknown state denies the step (owner, 2026-12-19).** The use check
   reads the object, the expiry and the end causes in one transaction. A read
   error, a timeout, an unknown action, an unknown object kind and an unknown
   state deny the step with `approval-unavailable` and write a denial entry.
   The step does not go to `ask`, because an `ask` can then reach a person
   whom an administrator disabled.
3. **A separate use entry (owner, 2026-12-19).** Each use writes an audit
   entry with the approval ID, the action and the object stable ID. The entry
   of the action also carries the approval ID, as ADR 402 decision 3 says.
4. **The rest of the proposal (lead, 2026-12-22).** Items 2 to 4 and 7 to 10 of the Proposal of
   RFC 142 give the detail of ADR 402 decisions 3 and 5 for this object: the
   refusals, the match on six values, the fixed expiry, the end transaction,
   the agent block and the reads. An approval that is known to be past its
   expiry or ended is no match, and the step goes to `ask`. The server checks
   the person who gets the `ask` again at that moment, so a disabled person
   never gets one. Decision 2 is for a state that the server cannot know.

## Consequences

- RFC 142 has the status accepted, with a pointer to this ADR.
- ADR 402 gets a "Changed by" item for this ADR. Its bounds, its match and
  its ends do not change.
- The change `dusty-approval` holds the scenarios of this object. The changes
  `dusty-run-names-delegation` and `revoke-stops-work` use the same form.
- RFC 142 does not ask about the choice "no expiry" of an "allow always"
  approval. This ADR does not decide it.
