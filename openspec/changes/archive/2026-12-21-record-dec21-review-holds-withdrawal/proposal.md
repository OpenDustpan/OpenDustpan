# Record the withdrawal of the draft review-holds

Part of #4100

## Problem

The OpenSpec draft `review-holds` describes a discovery job and a change order
that the server makes for a `terragrunt run-all`. ADR 416 decision 4 ended that
method. An agent that reads the draft can build work that the owner ended.

## Evidence

- ADR 429 decision 4 (owner, 2026-12-19): "The changes that follow the steps of
  the old exit test (`review-holds`, `record-names-cause` and
  `failure-in-one-unit`) get a new version for the new test, or the lead
  withdraws them." The lead withdrew `review-holds` on 2026-12-21.
- ADR 416 decision 4 (owner): "Remove the planned shim, discovery job and
  automatic change order."
- Each requirement of the draft is about a change order that discovery made, the
  token of a discovery job or its requester. None holds for a single workspace.
- No task of the draft was done.
- No accepted spec holds a capability of the draft.

## Fix boundary

Delete the draft. Keep its useful scenarios as a list on #4100, for the change
that builds multi-workspace operations. Do not change code, an accepted spec or
the drafts `record-names-cause` and `failure-in-one-unit`.

## Check

Compare the diff with ADR 429 decision 4. Run `make docs-lint` and
`make openspec-validate`.

## ADR check

- ADR 429 decision 4 (owner, 2026-12-19), quoted above. Changed by: none.
  Current rule: this ADR.
- ADR 416 decision 4 (owner), quoted above. Changed by: ADR 429 extends decision
  4. Current rule: this ADR, with ADR 427 and 429.
- Conflict: none.

## Open questions

none

Does step 5 of the exit test of ADR 429 lose its work? No. The step stays. The
change that builds multi-workspace operations covers it.
