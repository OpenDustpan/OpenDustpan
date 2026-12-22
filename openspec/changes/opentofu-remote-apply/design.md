## Context

`cli-driven-remote-execution` gives the configuration version, the run, the
sealed variables, the source of the runner and the signed log URL. This change
adds the second phase and the request to apply.

## Decisions

1. **The request is a gate, and not a state.** A phase has gates of the types
   `approval` and `confirmation` on main. The apply phase of a CLI run gets one
   gate more, of the type `apply-request`. The job waits in `awaiting-approval`
   until each gate is met. So no path can dispatch the apply phase with no
   request, and the table of transitions does not change.
2. **A request fills only its own gate.** `Approve` never fills an
   `apply-request` gate, and `RequestApply` never fills another one. The count
   of the gates compares the type first. The person who sent the request can
   also approve, in a second call, only when the rule allows it (`allowSelf`).
   On main, `allowSelf` limits the starter only (`Gate.counts`). This change
   gives the same limit to the requester, because the requester asks for the
   change too. The order does not matter: `RequestApply` refuses a person whose
   approval already fills such a gate, with `job.self-approval`. The answer says
   that the starter or another person must send the request.
3. **`auto-apply` is a request with a condition.** The run record keeps
   `auto-apply`. The server evaluates the condition after the plan phase, and again
   in the transaction of each approval. It fills the gate for the starter
   only when the decision record of `change.planned` has `autoApply: true` and
   no approval gate of the phase is open. A missing record counts as `false`. It
   checks `unit:run-apply` again at that time, because the start can be old. The record of the plan phase has the result
   `awaiting-approval`, and so `autoApply: false`, while a gate asks for an
   approval. So after the last approval the server evaluates `change.planned`
   again, for the same plan and with the signatures, and writes a new decision
   record. The newest record gives `autoApply`. The
   reconcile does this evaluation when a crash prevented it. A `deny` ends the
   run `errored`. A `warn` keeps it `false`.
   While the condition is not met, the run is
   `confirmed`, as ADR 452 decision 4 says. A person can still send the request.
4. **A stale plan ends the run.** `Spec` gets the field `StalePlan` with the
   values `replan` (the default) and `fail`. The start of a CLI run sets `fail`.
   In `afterRefusedDispatch`, a stale job with `fail` gets `phase-failed`. The
   reason is the text of ADR 452 decision 3 only when the plan read another
   state version. `job.CheckPlan` gives `ErrPlanStale` for two more causes, and
   each has its own text: "The plan is older than the maximum plan age. Run tofu
   apply again." and "The plan was redacted. Run tofu apply again." So
   `CheckPlan` returns three errors that wrap `ErrPlanStale`. The reconcile is
   the only place that reads the field.
5. **One table maps a job to a run.** `runStatusOf` and `runActionsOf` in
   `internal/api/tfe` are pure functions over the state, the phase, the gates and
   the end reason. An unknown value gives `errored` and no action.
6. **A saved plan needs no new state.** A run with `save-plan` has the same
   `apply-request` gate. It never gets the request of decision 3. Its expiry is
   the maximum plan age.
7. **A refresh of a CLI has two phases.** `Spec.Phases` of a refresh with the
   source kind `cli` gives `plan` and `apply`. The plan step has
   `-refresh-only`. Each other source keeps its phases.
8. **No time between the plan and the wait.** The CLI reads the run one time
   after the log of the plan, and it stops when the run is not confirmable. On
   main, `phase-done` gives `queued`, and only the reconcile, once a minute,
   gives `awaiting-approval`. So the store applies `phase-done` and
   `need-approval` in one transaction when the next phase has an open
   `apply-request` gate. And the call that fills the last gate starts the
   dispatch of this job after its commit. It runs the step of the reconcile for
   this one job, with the principal of the reconcile. So the freeze, the
   approval defaults, the lock, the busy unit and the plan are checked as in
   each tick, and there is no second dispatch path. After a crash, the next
   tick does it. `need-approval` keeps its own audit entry.
9. **A gate that no code evaluates refuses the job.** `jobGates.Enforced` reads
   only `change.propose` and `state.write`. Until the server evaluates
   `change.planned` and `change.apply` for a job, it refuses the start and the
   claim of each job with an apply phase on a unit that an enforced gate of
   these two points covers, with `job.gate-enforced`. The answer names the gate. `Enforced` gets the
   phases of the job, so a job with a plan phase only still starts.
10. **The wait has an end.** Main has none: the reconcile expires a job in
    `queued`, `dispatched` and `awaiting-state`, and nothing reads the timeout
    of a gate. So abandoned runs would fill the limit of open jobs of the unit.
    The reconcile gets the end of `awaiting-approval`. It applies `expire` to a
    job whose wait passed the shortest timeout of its gates (7 days by default),
    or whose plan passed the maximum plan age, what comes first. The API shows
    this time. The end by the timeout of a gate holds for each job that waits.
    The end by the plan age holds only for a job with `StalePlan` `fail`. Each
    other job waits until its timeout and plans again at the dispatch (ADR 102
    decision 7).
11. **The action of the requester holds at the dispatch.** The wait can take
    days. The dispatch checks `unit:run-apply` or `unit:run-destroy` of the
    requester again. When it is gone, the run ends `errored`, with an audit
    entry with the outcome denied. On an error of the authorizer the job stays
    `queued`, and nothing is applied.
12. **The variables are in the masker of the apply too.** A saved plan holds the
    values, so a provider can print one. The launcher of the apply phase reads
    the variables for the masker only, and writes no file. They stay sealed
    until the job ends.
13. **An apply that did nothing fails in the terminal.** The CLI shows a reason
    only when it reads the apply log, and it ends with exit code 0 unless the
    run is `errored` or `canceled`.
    - For a run that is `errored` or `canceled`, the server makes the log, as the
      plan change does for a plan. The CLI drops the first 3 lines of each apply
      log, so the text has 3 lines before it: the run, the workspace and an empty
      line.
    - For a run that is `discarded`, the log URL of the apply answers 422 with a
      JSON:API error that holds the text, after the checks of the token and of
      `job:read-logs`. go-tfe returns it as an error, so the
      CLI shows the text and ends with exit code 1.
14. **`tofu apply -auto-approve FILE`.** The CLI then sends no request, and reads
    the apply log at once. A read must never start an apply. So while a saved plan
    has no request, the status of the apply is `pending` and the log URL answers
    422, as in decision 13, with "This run
    waits for a request to apply. Run tofu apply FILE without -auto-approve."
    The run does not change. This differs from
    RFC 30, which says that such a run applies by the rule for `-auto-approve`
    (lead, 2026-12-22, forced by OpenTofu 1.12.7). When a later CLI sends
    `actions/apply` here, the usual path applies the run.

### The map of a run

| Job | Gates of the apply phase | Run status | `is-confirmable` | `is-cancelable` | `is-discardable` |
| --- | --- | --- | --- | --- | --- |
| `queued`, `dispatched` in the plan phase | - | `pending` | false | true | false |
| `running` in the plan phase | - | `planning` | false | true | false |
| `queued` after the plan, before the wait | no request | as the next row, but the CLI never sees it (decision 8) | true | true | true |
| `awaiting-approval` | no request | `planned`, or `planned_and_saved` | true | true | true |
| `awaiting-approval` | no request, `auto-apply` | `confirmed` | true | true | true |
| `awaiting-approval` | request, approval open | `confirmed` | false | true | true |
| `queued`, `dispatched` in the apply phase | all met | `confirmed` | false | true | false |
| `running` in the apply phase | all met | `applying` | false | true | false |
| `canceling` | - | the status of the phase | false | false | false |
| `succeeded` after an apply | - | `applied` | false | false | false |
| `succeeded` with no change | - | `planned_and_finished` | false | false | false |
| `rejected`, `expired` in the wait | - | `discarded` | false | false | false |
| `canceled` | - | `canceled` | false | false | false |
| `failed`, `blocked`, any other value | - | `errored` | false | false | false |

The e2e step of each row runs against each OpenTofu version of the matrix. The
status names come from go-tfe. A row changes only when the CLI shows that it
needs another name.

## Contract

```go
// GateApplyRequest is the gate of a run that waits for a request to apply.
const GateApplyRequest GateType = "apply-request"

// StalePlan says what a stale plan does to a job.
type StalePlan string

const (
	StalePlanReplan StalePlan = "replan"
	StalePlanFail   StalePlan = "fail"
)

// RequestApply records the request of a to apply the plan of the job id.
RequestApply(ctx context.Context, a Actor, id ID, plan PlanBinding) (Job, error)

// DiscardRequest rejects the job id that waits, for a.
DiscardRequest(ctx context.Context, a Actor, id ID) (Job, error)
```

`RequestApply` returns `ErrNotFound` for a job that the caller cannot read,
`identity.ErrDenied` with no `unit:run-apply` (or `unit:run-destroy` for a
destroy), `ErrPlanChanged` when `plan` is not the plan of the job,
`ErrPlanStale` for a plan above the maximum age, `ErrSelfApproval` for the case
of decision 2, `ErrTransition` when no `apply-request` gate is open, `ErrFinished` for a job at its end, and
`ErrPolicyDenied` for a job token.

`DiscardRequest` needs the same action as `RequestApply`, for the starter and for
each other person. It never uses `Approve`, whose reject needs `job:cancel`. It
returns `ErrNotFound`, `identity.ErrDenied`, `ErrFinished`, `ErrPolicyDenied` for
a job token, and `ErrTransition` when the job does not wait in
`awaiting-approval`. An open or a filled request makes no difference. It writes one
audit entry that names the principal.

| Route | Action | Object | Success | Errors |
| --- | --- | --- | --- | --- |
| `POST /api/v2/runs` with `speculative=false` | `unit:run-plan`, and `unit:run-apply` or `unit:run-destroy` by the operation | the workspace | 201 | 403, 404, 409, 422 |
| `POST /api/v2/runs/{run_id}/actions/apply` | `unit:run-apply` or `unit:run-destroy` | the workspace | 202, no body | 403, 404, 409 |
| `POST /api/v2/runs/{run_id}/actions/discard` | `unit:run-apply` or `unit:run-destroy` | the workspace | 202, no body | 403, 404, 409 |
| `POST /api/v2/runs/{run_id}/actions/cancel` | `job:cancel` | the workspace | 202, no body | 403, 404, 409 |
| `GET /api/v2/applies/{apply_id}` | `job:read` | the workspace | 200, `log-read-url` only with `job:read-logs` | 404 |

`apply_id` is `apply-` and the ID of the job without its prefix.

## Structure

`RequestApply` and `Approve` make their record through the unexported
constructor `newGateSignature(gateType, actor, plan)`. The store counts a
signature only for a gate of the same type. So a caller cannot make one record
that fills both types.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Handler | the action on the workspace of the run, the form of the run ID, an empty or small body | an ID with another prefix, the ID of a run of another namespace, a caller with `job:approve` only |
| Job service | the action again, no job token, the plan binding | a job token, a changed plan, a job of another unit |
| Job store | the count by gate type, the fence, the age of the plan in the transaction | an approval record given for an `apply-request` gate, and the reverse |
| Dispatch | each gate is met | a dispatch event with an open `apply-request` gate |
| Argument parser | the grammar of a resource address, at most 100 addresses with 1,024 bytes each | `;`, a newline, `-chdir=x`, a quote outside an instance key, 10,000 entries. `aws_instance.a["key"]` is valid |
| Step | one argument for each address, no shell | an address that looks like a flag stays in the value of `-target=` |

Each refusal of the first three layers writes one audit entry with the outcome
denied.

## Threat model

| STRIDE | Threat | Guard | Test |
| --- | --- | --- | --- |
| E | `-auto-approve` applies a change that needs an approval | the approval gate stays open, whatever `auto-apply` says | an e2e step with an approval default and `-auto-approve` |
| E | A person who may only plan sends `actions/apply` | the action at the handler and at the service | the planner role gets 403, and no request is stored |
| T | The state changes between the approval and the apply | the check of the plan at the dispatch | a state write between the plan and `yes` |
| S | A run ID of another namespace | the lookup is by the workspace of the run | 404 with the body of an unknown run |
| R | Nobody can say who applied | the audit entry names the principal of the request, apart from the starter | the entry of a request by a second person |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| The CLI ends while the run waits | none | the job waits until the end of decision 10, then `expired` |
| The server restarts while the run waits | the CLI polls again | the gate is in the store, nothing is lost |
| The runner stops in the apply phase | ADR 100 decision 9 | `failed`. The change is never repeated |
| The gate engine does not answer | the decision has no `autoApply` | the run stays `confirmed`, and a person sends the request |
| The server stops between the last gate and the dispatch | the reconcile dispatches the job | at most 1 minute later |
