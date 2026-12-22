# Record the withdrawal of the unit failure draft

Part of #4100

## Problem

The draft `failure-in-one-unit` describes what a change order with a discovery
job does when the apply of one unit fails. ADR 416 decision 4 removed the
discovery job, so nothing can start that path. An agent that reads the draft can
build work that has no user.

## Evidence

- ADR 429 decision 4 names `failure-in-one-unit` as a draft that gets a new
  version for the new exit test, or that the lead withdraws. On 2026-12-22 the
  lead decided to withdraw it.
- No task of the draft was done:
  `git grep -c -e '- \[x\]' 59ab2ca4d -- openspec/changes/failure-in-one-unit/tasks.md`
  prints nothing.
- Task 1.6 of `operation-terragrunt` covers the reported failure, the kept state
  and no automatic replay.

## What the withdrawal does not cover

`operation-terragrunt` does not say yet that a unit that depends on a failed unit
does not apply, while a unit with no such dependency does. On
2026-12-22 the point went to the session that owns that change, and to #4100, so
that it is not lost:

- **WHEN** the apply of one unit fails
- **THEN** each unit that depends on it, directly or through other units, does not
  apply, and each unit with no such dependency applies

## Fix boundary

Delete the draft. In `record-names-cause`, say that the two places that name the
draft refer to a withdrawn one. Do not change code. `record-names-cause` keeps
its other stale text: ADR 429 decision 4 gives it a new version or a withdrawal
of its own.

## Check

Compare the diff with ADR 429 decision 4. Run `make docs-lint` and
`make openspec-validate`.

## ADR check

- ADR 429 decision 4 (owner, 2026-12-19). Changed by: none. Current rule: this
  ADR.
- ADR 416 decision 4 (owner): "Remove the planned shim, discovery job and
  automatic change order." Changed by: ADR 429 extends decision 4. Current rule:
  this ADR, with ADR 427 and 429.
- Conflict: none.

## Open questions

none
