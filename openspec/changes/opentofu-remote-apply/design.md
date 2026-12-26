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
   Decision 18 says when a request for a destroy needs a fresh authentication.
   The request gate does not count for
   `MaxApprovalGates`, and it has no part in the matching of the approvers. An
   agent never sends a request: the service and the store refuse it.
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
   reconcile does this evaluation when a crash prevented it. A `warn` keeps it
   `false`. This second evaluation is only for a run with `auto-apply` and an
   open request gate. A `deny` then rejects the job, so the run ends `discarded`
   with the name of the gate as the reason. When a person filled the request gate in
   the meantime, the job is `queued`. The `deny` is then `phase-failed`, and the run ends
   `errored` with the same reason. An error leaves the run waiting with the cause
   `gate-error`, and decision 15 refuses each request and each dispatch. When the
   job is `queued` at that time, the refused dispatch puts it back into the wait
   (`need-approval`) with the same cause and the same end of the wait.
   While the condition is not met, the run is
   `confirmed`, as ADR 452 decision 4 says. A person can still send the request.
4. **A stale plan ends the run.** `Spec` gets the field `StalePlan` with the
   values `replan` (the default) and `fail`. The start of a CLI run sets `fail`.
   In `afterRefusedDispatch`, a stale job with `fail` gets `phase-failed`. The
   reason is the text of ADR 452 decision 3 only when the plan read another
   state version. `job.CheckPlan` gives `ErrPlanStale` for two more causes, and
   each has its own text: "The plan is older than the maximum plan age. Run tofu
   apply again." and "The plan was redacted. Run tofu apply again."
   (lead, 2026-12-26). The end of the run is the same for each cause. So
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
   these two points covers, with `job.gate-enforced`. As for a gate of
   `change.propose` in the plan change, the run ends `errored` with no job, and the
   log that the server makes names the gate. The jobs API answers 403, as on
   main. `Enforced` gets the phases of the job, so a job with a plan phase only
   still starts.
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
15. **Nothing is applied with no answer of the gates.** ADR 224 decision 13
    (owner) says that an error of an enforced gate stops the change, and that the
    change then waits with the cause `gate-error`. When an enforced gate of
    `change.planned` covers the unit, the server evaluates it before it ends the
    plan phase, while the runner still holds the claim. The evaluation has a
    limit that fits in the time for the end of a phase.
    - `allow`, `warn` or an approval outcome: one transaction writes the end of the
      phase, the start of the wait (decision 8), the ID of the decision record and
      one approval gate for each requirement of the record. When the store cannot
      hold a requirement, for example above `MaxApprovalGates`, the phase fails.
      Each later evaluation (decision 3, or after a break-glass) stores the gates
      of its new requirements with its record too, and the job waits again. An
      evaluation that passes while each gate is met applies `approved` in the
      transaction of its record, so that no job waits with nothing left to do.
    - `deny`: the phase that runs fails (`phase-failed`), and the run ends `errored`.
      Its log names the gate and the decision record.
    - An error, or an engine that does not answer: the same transaction ends the
      phase and starts the wait, with the cause `gate-error`. The CLI shows the plan
      and asks. A `yes` gets 409 with a text that names the gate and the
      decision record, so the CLI ends with exit code 1. With `-auto-approve`, the
      run waits as `confirmed`. A break-glass on the record evaluates the point
      again. Nothing else does. The wait ends as in decision 10.
    - `RequestApply` refuses a missing record, a `deny` and an error, with
      `ErrGateUnanswered` and a denied audit entry. It accepts a record whose
      requirements still wait, because the request can come before the approvals.
    - Defense in depth: the dispatch reads the newest record again. It refuses the
      same three cases, and a record with a requirement that the approvals of the
      job do not meet, also when the gates in the store are all filled.
    A gate with `onError: skip`, or in `evaluate` mode, stops nothing, as the ADR
    says. While the job is `canceling`, the end of the plan phase gives `canceled`
    for each answer, also for a `deny` or an error, and no wait starts. So the
    store applies `need-approval` only when `phase-done` gave `queued`.
16. **A plan with changes has its own exit code.** `tofu plan -detailed-exitcode`
    ends with 0 for no change and with 2 for changes. On main, each exit code
    other than 0 fails a step in three places: the launcher stores no plan, it
    reports the phase as failed, and the server refuses the success
    (`ErrUnprovenSuccess`). A step gets the field `changesExitCode`. The server sets it
    to 2 on the plan step of a CLI run, and nowhere else. One method on the step
    says if an exit code is a success, and all three places call it.
    The server decides "no change" from the exit code that the step record already has, so the
    end of the phase needs no new field. With 0, it ends the job (`last-phase-done`)
    with no apply phase. With 2, the plan must be stored. A launcher that does not
    know the field would fail each plan with changes. So an assignment with the field
    has a higher assignment version, and the server gives it only to a runner that
    knows this version.
17. **An apply that gives no result has the outcome unknown** (ADR 439, owner).
    When the runner disappears after the start of the apply, or the tool gets
    `SIGKILL` before it ends, no signed result can say what changed. The state of the
    job is `failed` and its outcome is unknown, so the run is `errored`. The state
    lock stays until a person examines the infrastructure and releases it with the
    audited force-unlock. The log that the server makes says this. The change
    `operation-lifecycle` builds the outcome and the lock.
18. **The fresh authentication of a destroy** (lead, 2026-12-26). On main,
    `checkDestroyProof` in the store asks for a fresh step for each approve verdict
    on a destroy. #4006 brought this check, and #5259 extended it. Its rules are ADR 212
    decision 3, ADR 225 decision 5, ADR 227 decisions 2 and 5, and ADR 385. Each
    one speaks of an approval of a destroy. None speaks of a request, and ADR 452
    decision 2 says that the request is no approval.
    - A request needs no fresh step only when both are true: the source kind of
      the job is `cli`, and the request came with an access token. A CLI token cannot give
      a step.
    - Each other request, for example from a session of the console, keeps the check.
    - Each approval of a destroy keeps the check, whatever its source.
    - When the setting `freshAuthEnabled` is off, the check asks for no step, as on
      main.
    - Each request still needs `unit:run-destroy`, at the handler, at the service and
      again at the dispatch (decision 11). The job still meets the gates of
      `change.apply`.
    - Only a request whose credential kind is exactly `access-token` counts as a request
      with an access token. Each other kind, also an empty one, keeps the check.
      On main, an empty kind counts as an access token in other places, and here
      that would skip the check.
    - A service principal can send such a request, for example a CI job. It holds
      `unit:run-destroy`, and it approves nothing. Its approval of a destroy stays
      refused as on main.
    - For `auto-apply`, no request comes with a token after the plan. So the start
      stores the kind of its credential, and the server uses that kind when it fills
      the gate for the starter. A run that a session started keeps the check, so the
      gate stays open.
    So on a unit with no approval rule, a CLI token with `unit:run-destroy` can
    destroy with no fresh step, also with the setting on. A service principal can do
    this too (lead, 2026-12-26). The user page says both, and names the way to
    prevent them: an approval rule for a destroy on the workspace. Each approver
    then needs the fresh step.
    The audit entry of the request names the principal, also a service principal,
    and says that no fresh step was made.
    The service writes the new value `token` into the authentication of the record
    of such a request. The store checks this value before each other rule, when it
    makes a job and when it changes one. It accepts `token` only for the verdict
    approve on an `apply-request` gate of a destroy with the source kind `cli`. It
    refuses each other record with `token` with `ErrAuthStale`: an approval, a
    confirmation, a rejection and a record in a new job.

### The map of a run

| Job | Gates of the apply phase | Run status | `is-confirmable` | `is-cancelable` | `is-discardable` |
| --- | --- | --- | --- | --- | --- |
| `queued`, `dispatched` in the plan phase | - | `pending` | false | true | false |
| `running` in the plan phase, also while the gates are evaluated (decision 15) | - | `planning` | false | true | false |
| `queued` after the plan, before the wait | no request | as the next row, but the CLI never sees it (decision 8) | true | true | true |
| `awaiting-approval` | no request | `planned`, or `planned_and_saved` | true | true | true |
| `awaiting-approval` | no request, `auto-apply` | `confirmed` | true | true | true |
| `awaiting-approval` | no request, cause `gate-error` | as with no request. `actions/apply` answers 409 (decision 15) | true | true | true |
| `awaiting-approval` | request, approval open | `confirmed` | false | true | true |
| `queued`, `dispatched` in the apply phase | all met | `confirmed` | false | true | false |
| `running` in the apply phase | all met | `applying` | false | true | false |
| `canceling` | - | the status of the phase | false | false | false |
| `succeeded` after an apply | - | `applied` | false | false | false |
| `succeeded` with no change | - | `planned_and_finished` | false | false | false |
| `rejected`, `expired` in the wait | - | `discarded` | false | false | false |
| `canceled` | - | `canceled` | false | false | false |
| `failed` (also with the outcome unknown), `blocked`, any other value | - | `errored` | false | false | false |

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

// ErrGateUnanswered means that an enforced gate of change.planned gave no
// answer that allows the request: no record, a deny or an error.
var ErrGateUnanswered = errors.New("a gate of the plan gave no answer that allows the apply")

// ConfirmAuthToken marks a request to apply that came with an access token.
// It is no fresh authentication, and no approval can have it.
const ConfirmAuthToken ConfirmAuth = "token"

// Step gets the field ChangesExitCode (changesExitCode): the exit code, other
// than 0, that means success with changes. 0 means that the step has none.
// Phase gets the field Decision: the ID of the newest decision record of
// change.planned. Empty means that no record exists.
// Job gets the field StartCredential: the kind of the credential of the start.
// An empty value keeps the check of decision 18.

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
`ErrPolicyDenied` for a job token, `ErrAgentDenied` when `a` is an agent,
`ErrAuthStale` when decision 18 asks for a fresh step, and
`ErrGateUnanswered` when decision 15 refuses the request. Its code is
`job.gate-unanswered`, with the status 409: the evaluation ended earlier, so the
state of the job refuses the request, and not the engine at this call.

`DiscardRequest` needs the same action as `RequestApply`, for the starter and for
each other person. It never uses `Approve`, whose reject needs `job:cancel`. It
returns `ErrNotFound`, `identity.ErrDenied`, `ErrFinished`, `ErrPolicyDenied` for
a job token, and `ErrTransition` when the job does not wait in
`awaiting-approval`. An open or a filled request makes no difference. It writes one
audit entry that names the principal.

| Route | Action | Object | Success | Errors |
| --- | --- | --- | --- | --- |
| `POST /api/v2/runs` with `speculative=false` | `unit:run-plan`, and `unit:run-apply` or `unit:run-destroy` by the operation | the workspace | 201, also for a run that a gate refused (decision 9) | 403, 404, 409, 422 |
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
| Job service | the action again, no job token, no agent, the plan binding, the decision record | a job token, an agent, a changed plan, a job of another unit, a record with an error |
| Job store | the count by gate type, the fence, the age of the plan in the transaction | an approval record given for an `apply-request` gate, and the reverse |
| Dispatch | each gate is met, and the decision record is no `deny` and no error and has no requirement that waits | a dispatch event with an open `apply-request` gate, one with a missing record under an enforced gate, and one with filled gates and a requirement that nobody met |
| Argument parser | the grammar of a resource address, at most 100 addresses with 1,024 bytes each | `;`, a newline, `-chdir=x`, a quote outside an instance key, 10,000 entries. `aws_instance.a["key"]` is valid |
| Step | one argument for each address, no shell | an address that looks like a flag stays in the value of `-target=` |

Each refusal of the first three layers writes one audit entry with the outcome
denied.

## Threat model

| STRIDE | Threat | Guard | Test |
| --- | --- | --- | --- |
| E | `-auto-approve` applies a change that needs an approval | the approval gate stays open, whatever `auto-apply` says | an e2e step with an approval default and `-auto-approve` |
| E | A person confirms before a gate gave its answer, or after the engine failed | the evaluation before the end of the plan phase, and the record at the request and at the dispatch | an engine that never answers: `yes` gets 409, and nothing is applied |
| E | A gate of the plan asks for an approval, and nobody gives it | one approval gate for each requirement, and the requirements of the record at the dispatch | an `approval` outcome on a unit with no approval default: `yes` applies nothing |
| E | A person who may only plan sends `actions/apply` | the action at the handler and at the service | the planner role gets 403, and no request is stored |
| T | The state changes between the approval and the apply | the check of the plan at the dispatch | a state write between the plan and `yes` |
| S | A run ID of another namespace | the lookup is by the workspace of the run | 404 with the body of an unknown run |
| E | A person uses the request to pass the fresh step of a destroy | the step stays for each approval and for each request with no CLI token | an approval of a destroy with a token, and a console request with no step |
| R | Nobody can say who applied | the audit entry names the principal of the request, apart from the starter | the entry of a request by a second person |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| The CLI ends while the run waits | none | the job waits until the end of decision 10, then `expired` |
| The server restarts while the run waits | the CLI polls again | the gate is in the store, nothing is lost |
| The runner stops in the apply phase, or the tool gets `SIGKILL` | ADR 439 | `failed` with the outcome unknown. The state lock stays until the audited force-unlock. The change is never repeated |
| The gate engine does not answer at the end of the plan | decision 15 | the job waits with the cause `gate-error`. Each request gets 409, and nothing is applied |
| The gate engine does not answer after the last approval | decision 15 refuses each request and each dispatch | the run waits with the cause `gate-error`, until a break-glass or the end of decision 10 |
| The server stops while it evaluates the gates of the plan | the phase did not end, so the runner sends its end again | the evaluation runs again |
| The server stops between the last gate and the dispatch | the reconcile dispatches the job | at most 1 minute later |
