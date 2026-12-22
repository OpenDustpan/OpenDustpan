# 436. The summary check of a review request and the values of the apply timing

Status: accepted · 2026-12-21. Records a decision of the project owner of 21 December 2026 on four points that ADR 359 left open, and decisions of the lead.

Changes:

- Extends ADR 359 decision 3: the name of the summary check, and which plan states make it pass, fail or stay pending.
- Extends ADR 359 decision 9: the values of the apply timing, and the order of resolution between the levels.

## Context

ADR 359 decision 3 gives each review request one required summary check with
a fixed name. Decision 9 lets the namespace and the collection set a default
for the apply timing, and allow or forbid an override below them. Its section
"Not decided here" leaves the name, the plan states, a unit that waits for an
approval, the values and the order of resolution open.

The lead put four rules to the project owner on 21 December 2026. The owner
answered:

```text
"Accept the check rules"
```

## Decision

1. **The name (owner, 2026-12-21).** The summary check has the name
   `opendustpan/plans`. A team can require it in the branch protection of its
   Git host.
2. **Pass and fail (owner, 2026-12-21).** The check passes only when every
   plan succeeded or found no changes. A failed plan or a missing plan fails
   it.
3. **An approval that is due does not fail the check (owner, 2026-12-21).** A
   unit that waits for an approval does not fail the check, because the plan
   itself worked. The approval still blocks the apply.
4. **A plan that runs keeps the check pending (lead, 2026-12-21).** While a
   plan is not at its end, the check is pending and not failed, also when
   another plan failed. This is the reading of decision 2 by the lead.
5. **The values of the apply timing (owner, 2026-12-21).** The values are
   `post-merge` and `pre-merge`. The default is `post-merge`.
6. **The order of resolution (owner, 2026-12-21).** If a namespace or a
   collection forbids overrides, its setting wins. If both forbid them, the
   widest one wins. Else the setting closest to the stack or workspace wins.
7. **A preview approval that is due keeps the check pending (lead,
   2026-12-21).** Direction 6 of RFC 143 (owner, 2026-12-05) stands: the check
   stays pending until a valid preview approval exists for the head. The text of
   the check says so and says who can approve. This applies when a plan of an
   untrusted ref needs a preview approval. A plan that needs none, for example
   under ADR 413 decision 2, does not wait. Decision 3 is about the approval of
   an apply and does not change this.
8. **A review request that affects no unit passes (lead, 2026-12-21).** The text
   of the check is "No stacks or workspaces affected". The server compares all the
   changes of the review request with the units, and not only the last push. So a
   later push that touches no unit does not hide a failed plan. The server reports
   this result only after the match ended with no error. An error in the match, or
   a push that the server refused, never gives a green check. A failed match keeps
   the check pending (lead, 2026-12-22). The text says why it waits and names one
   command that tries again. The next push tries again too.

## Not decided here

The other points of "Not decided here" of ADR 359 stay open. For example: the
list of comment commands, how a commenter maps to a principal, and how the
table shows resource addresses.

## Consequences

- A green check says that the plans worked, or that the review request affects
  no stack or workspace. It does not say that a person
  approved the apply. The docs page of the check says so.
- A branch protection that requires the check does not wait for the approval of
  an apply. The approval gate of the apply does that.
- The spec of the change `report-plans-on-review-request` counted a unit that
  waits for an approval as not passed. It now follows decision 3.
