Issue: #4117. Roadmap: `docs/roadmap.md` (CLI-driven remote execution).

## Why

**Persona: Developer.** A developer runs `tofu apply` on a workstation. The
workspace has `execution-mode` `agent`, so the plan and the apply must run on a
runner, with the credentials of the runner. When a rule needs the approval of
another person, the terminal waits and then shows the apply.

The user path:

1. **CLI.** The developer runs `tofu apply`. The CLI shows the log of the plan
   and asks for a confirmation.
2. **CLI.** The developer answers `yes`. When a rule needs an approval, the CLI
   waits.
3. **API or console.** Another person approves the job.
4. **CLI.** The CLI shows the log of the apply to its end.
5. **Docs page.** The page `docs/guides/remote-execution.md` of the plan change
   gets the sections for the apply, the approvals and the cancel.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The state changed after the plan. | The run is `errored`: "The state changed after the plan. Run tofu apply again." | `tofu apply` |
| The person may plan, but not apply. | The CLI stops with its own text, "Insufficient rights to apply changes". The API answers 403 with the action `unit:run-apply` or `unit:run-destroy`. | `tofu plan` |
| An approver rejected the job, or nobody approved in time. | The run is `discarded`. The job names who rejected it, or says that the wait ended. | `tofu apply` |
| The saved plan is older than the maximum plan age. | The run is not confirmable, and the CLI names its status. | `tofu plan -out FILE` |
| An address of `-target` or `-replace` is not valid. | 422 that names the attribute, not the value. | `tofu plan -target ADDRESS` |

## What Changes

- A configuration version with `speculative=false` is accepted, and its run is
  one job with the phases `plan` and `apply`.
- `actions/apply` and `actions/discard` work. A new method of the job service
  records the request to apply. It approves nothing.
- `auto-apply` is the request to apply, made at the start.
- A saved cloud plan (`tofu plan -out FILE`, `tofu apply FILE`).
- The `remote` backend.
- `is-destroy`, `refresh-only`, `target-addrs` and `replace-addrs` for an apply.

Out of scope:

- The plan, its upload, its variables, its log and the parser of the addresses.
  The change `cli-driven-remote-execution` builds them.
- The TFE agent pool API (ADR 350 decision 4) and `force-cancel`.
- The evaluation of the gates of `change.planned` and `change.apply` for a job.
  This change reads their result when it exists. Until then, an enforced gate at
  one of these points refuses the job. No gate is skipped.
- The run page of the console.

Depends on:

- `cli-driven-remote-execution`.
- The change `launcher-stored-plan` (#5662): the launcher stores the plan and
  applies exactly that plan.
- The claim of the apply phase, which comes after #5662.
- The state write of the job token in an apply phase.

## What main already does

- `startsOnRunner` in `pkg/dustpan/jobservice.go` refuses each operation other
  than `plan`. `applySteps` and `destroySteps` already hold the steps.
- `job.Service` has `Approve` and `Confirm`. `Confirm` is for the job of an
  agent, and needs a fresh authentication. No method records a request to apply.
- The store checks the plan at the dispatch of an apply phase
  (`job.CheckPlan`). The reconcile sends a stale job back to its plan phase
  (`afterRefusedDispatch` in `pkg/job/reconcile.go`).
- The table of transitions allows `queued` + `phase-failed` = `failed`. So a
  stale job can end with no new state.
- `gate.PointChangePlanned` exists, but `pkg/gate/jobgate` evaluates only the
  approval defaults. No job has a decision record of `change.planned`.
- Nothing reports a plan with no change:
  `git grep detailed-exitcode -- 'pkg/*.go' 'internal/*.go'` finds no line.

## ADR check

- **ADR 452** (owner, 22 December 2026). All decisions apply. Changed by: none.
  Quote of decision 2: "`actions/apply` is a request to apply. It is not an
  approval." Quote of decision 4: "The job applies with no second call only when
  the decision record of `change.planned` has `autoApply: true` and no approval
  requirement waits." Conflict: none.
- **ADR 254** (not owner-tagged). ADR 452 changes decisions 1, 7, 9 and 10.
  Current rule: this ADR, with ADR 300, 310, 350 and 452. Conflict: none.
- **ADR 229 decision 3** (owner). Quote: "`autoApply` is `true` only when the
  result is `allow`." Current rule: this ADR, with ADR 286. This change reads
  `autoApply` and never sets it. Conflict: none.
- **ADR 225** (decisions 1, 2, 4, 5, 6 and 9 are owner-tagged). The approval
  rules decide who approves and how many. The request to apply fills no place of
  an approval. Conflict: none.
- **ADR 102 decision 7** (not owner-tagged). Quote: "The job then goes back to
  its plan phase (`replan`), plans again, and asks for approval again." ADR 452
  decision 3 changes it for the run of a CLI only. Conflict: none.
- **ADR 100 decisions 4, 7, 10 and 11** (not owner-tagged). ADR 452 extends
  decision 4 with the phases of a refresh. This change adds no state and no
  transition. Conflict: none.
- **ADR 213 decision 3** (not owner-tagged). Quote: "When the plan phase of a
  job finds no change, the job ends `succeeded`." The run is then
  `planned_and_finished`. Conflict: none.
- **ADR 134 decision 9** (owner). A newer owner decision of 19 December 2026
  makes the grace period a setting of the runner pool. #5672 records it. This
  change sets no grace period. Conflict: none.
- **ADR 310 decisions 2 and 3** (owner). A targeted run is marked in the audit
  (task 3.2). The values of a run stay sealed "for the run only": the apply phase
  reads them for the masker, and the end of the job deletes them. Conflict: none.
- **ADR 350 decision 4** (owner). The server does not serve the agent pool API.
  Conflict: none.

## Open questions

none

Questions that were considered:

- Who may send the request? The holder of `unit:run-apply`, or of
  `unit:run-destroy` for a destroy, also when another person started the run
  (ADR 452 decision 2).
- What does `auto-apply` do while no job has a decision record of
  `change.planned`? The job has no `autoApply: true`, so the run waits for a
  request. In the CLI, `-auto-approve` never sends one, so the CLI would wait
  until the plan is too old. Therefore the evaluation of `change.planned` for a job is a
  condition of the task for `auto-apply` (tasks 4.1), and the server refuses
  `auto-apply` at the start until then. The refusal names `tofu apply` with no
  flag. ADR 452 decision 4 gives the rule. The refusal is only the order of the
  work.
- Can a request arrive before the plan ends? No. `RequestApply` needs a plan
  phase at its end.
- What does the CLI see when an approval takes days? It polls while the run is
  `confirmed`. A CLI that stopped changes nothing in the job.
- Does a stale plan replan when another person approved it? No. The approval
  bound the old plan, and the run ends (ADR 452 decision 3).

## Usability

- The docs page says that the terminal waits, that Ctrl-C asks for a cancel, and
  how an approver finds the job.
- The wait message of the CLI names no approver. The start log of the plan phase
  names the job ID, so that the person can send it to an approver.
