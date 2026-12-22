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
   also approve, when the rule allows it (`allowSelf`). That is a second call.
3. **`auto-apply` is a request with a condition.** The run record keeps
   `auto-apply`. After the plan phase, the server fills the gate for the starter
   only when the decision record of `change.planned` has `autoApply: true` and
   no approval gate of the phase is open. A missing record counts as `false`. It
   checks `unit:run-apply` again at that time, because the start can be old.
4. **A stale plan ends the run.** `Spec` gets the field `StalePlan` with the
   values `replan` (the default) and `fail`. The start of a CLI run sets `fail`.
   In `afterRefusedDispatch`, a stale job with `fail` gets `phase-failed` with
   the fixed reason of ADR 452 decision 3. The reconcile is the only place that
   reads the field.
5. **One table maps a job to a run.** `runStatusOf` and `runActionsOf` in
   `internal/api/tfe` are pure functions over the state, the phase, the gates and
   the end reason. An unknown value gives `errored` and no action.
6. **A saved plan needs no new state.** A run with `save-plan` has the same
   `apply-request` gate. It never gets the request of decision 3. Its expiry is
   the maximum plan age.
7. **A refresh of a CLI has two phases.** `Spec.Phases` of a refresh with the
   source kind `cli` gives `plan` and `apply`. The plan step has
   `-refresh-only`. Each other source keeps its phases.

### The map of a run

| Job | Gates of the apply phase | Run status | `is-confirmable` | `is-cancelable` | `is-discardable` |
| --- | --- | --- | --- | --- | --- |
| `queued`, `dispatched` in the plan phase | - | `pending` | false | true | false |
| `running` in the plan phase | - | `planning` | false | true | false |
| `awaiting-approval` | no request | `planned`, or `planned_and_saved` | true | true | true |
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
```

`RequestApply` returns `ErrNotFound` for a job that the caller cannot read,
`identity.ErrDenied` with no `unit:run-apply` (or `unit:run-destroy` for a
destroy), `ErrPlanChanged` when `plan` is not the plan of the job,
`ErrPlanStale` for a plan above the maximum age, `ErrTransition` when no
`apply-request` gate is open, `ErrFinished` for a job at its end, and
`ErrPolicyDenied` for a job token.

| Route | Action | Object | Success | Errors |
| --- | --- | --- | --- | --- |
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
| Argument parser | the grammar of a resource address, at most 100 addresses with 1,024 bytes each | `;`, a newline, `-chdir=x`, a quote, 10,000 entries |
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
| The CLI ends while the run waits | none | the job waits until its approval timeout, then `expired` |
| The server restarts while the run waits | the CLI polls again | the gate is in the store, nothing is lost |
| The runner stops in the apply phase | ADR 100 decision 9 | `failed`. The change is never repeated |
| The gate engine does not answer | the decision has no `autoApply` | the run stays `planned`, and a person sends the request |
