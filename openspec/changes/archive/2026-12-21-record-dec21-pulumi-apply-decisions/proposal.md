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

## Open questions

none
