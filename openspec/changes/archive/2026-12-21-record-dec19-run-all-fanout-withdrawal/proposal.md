# Record the withdrawal of the run-all fan-out drafts

Part of #4100

## Problem

Three OpenSpec drafts still describe a discovery job, a fan-out of jobs and a
dependency-gated apply. The project owner withdrew them on 19 December 2026.
An agent that reads a draft can build work that the owner ended. The draft
`failure-in-one-unit` still names an owner question that has an answer.

## Evidence

- ADR 429 decision 4 (owner, 2026-12-19): "The OpenSpec changes that follow
  the fan-out plan of ADR 304 are withdrawn: `run-all-on-runner-discovery`,
  `run-all-on-runner-fanout-plan-apply-jobs` and
  `run-all-on-runner-dependency-gated-apply`."
- No task of the three drafts was done:
  `git grep -c -e '- \[x\]' 5a2e42462 -- openspec/changes/run-all-on-runner-*/tasks.md`
  prints nothing.
- No capability of the three drafts is in the accepted specs:
  `ls openspec/specs | grep run-all` prints neither `run-all-discovery` nor
  `run-all-fanout`.

## Fix boundary

Delete the three drafts. In `failure-in-one-unit`, correct the notice at the
top, the exit test, the evidence and the line numbers, the ADR check, the
dependencies and the open questions, and the lines of the design and the tasks
that name a deleted draft or the change order core. Do not change code.

The drafts `review-holds` and `record-names-cause` have the same stale text:
the notice, the old exit test and dependencies on the deleted drafts. ADR 429
decision 4 gives them a new version or a withdrawal by the lead, so this record
does not change them.

## Check

Compare the diff with ADR 429 decision 4. Run `make docs-lint` and
`make openspec-validate`.

## ADR check

- ADR 429 decision 4 (owner, 2026-12-19), quoted above. Changed by: none.
  Current rule: this ADR.
- ADR 416 decision 4 (owner): "Remove the planned shim, discovery job and
  automatic change order." Changed by: ADR 429 extends decision 4. Current
  rule: this ADR, with ADR 427 and 429.
- Conflict: none.

## Open questions

none

Does this record withdraw `failure-in-one-unit`? No. ADR 429 decision 4 lets
the lead choose between a new version and a withdrawal. The draft stays, with
that question open.
