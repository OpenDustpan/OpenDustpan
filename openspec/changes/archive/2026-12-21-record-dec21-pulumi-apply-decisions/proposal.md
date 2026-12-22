# Record the decisions on the apply of an approved Pulumi plan

Part of #5570

## Problem

ADR 102 decision 7 ends with a promise that the Pulumi CLI cannot give: that
an update never makes a change that no person approved. A developer who
approves a Pulumi plan must know what the approval covers. The project owner
decided three points on 21 December 2026 and one more on 22 December 2026, and
no ADR has them.

## Evidence

The table in the "Context" of ADR 437 gives the result of each case with the
real CLI versions 3.200.0, 3.250.0, 3.262.0, 3.268.0 and 3.282.0. Issue #5570
has the same limits.

## Fix boundary

Add ADR 437 and the change links of ADR 102 and ADR 299. No code changes. The
apply of a Pulumi plan on a runner is a later change with its own spec.

## Check

Compare the decisions 1 to 4 of ADR 437 with the answers of the owner. Check that
each point that the owner did not decide is marked (lead). Run `make docs-lint`.

## ADR check

- ADR 102 decision 7: "OpenDustpan never lets an update make a change that no
  person approved." The text of the ADR says that the owner approved its
  decisions. The owner accepted the change of this sentence on 21 December
  2026. Current rule: ADR 102, with ADR 190, 194, 210, 220, 299, 307, 353 and
  378. None of them changes this sentence.
- ADR 299 decision 9 (owner): "a Pulumi update plan only when the Pulumi CLI
  marks update plans stable". ADR 437 keeps the level L1 for Pulumi. No
  conflict.
- ADR 299 decision 11 (owner): an approval at L1 stays when the new plan has the
  same set of operations. The owner accepted on 22 December 2026 that a new
  unknown or masked property of a Pulumi plan also resets it. No conflict.
- ADR 353 decision 4: the check that the two parts of a plan agree is an opt-in
  setting. ADR 437 keeps it, and says that it cannot cover a destroy. No
  conflict.
- ADR 299 decision 3: a review in mode 1 binds at L0 at most. ADR 437 keeps it, and
  says what that means for an unknown property. No conflict.
- ADR 190 and ADR 191 decision 4: a change order has two part hashes for each
  unit plan. ADR 437 leaves the plan of a Pulumi destroy in a change order to a
  later ADR. No conflict.

## Open questions

none

Considered:

- Does a destroy need the oldest CLI version? Yes, decision 4 (lead).
- Does the rule on a new unknown property hold at L0? No, decision 3 (owner, 2026-12-22): L0
  does not bind to a plan.
- Does another text of the preview of a destroy need a new approval? No, decision
  7 (lead): the state version decides what the destroy deletes.
