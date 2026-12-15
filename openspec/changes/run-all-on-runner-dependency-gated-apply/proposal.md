Issue: #4100.

**Do not schedule this draft.** ADR 416 decision 4 ends the discovery job and the shim that this draft builds. The exit test step of ADR 304 that it names stays in force until the owner decides the goal of milestone 9 (open owner question 1 of [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md)). See [native Terragrunt](../operation-terragrunt/proposal.md). The text below records the earlier design.

Exit test: `docs/adr/0304-native-run-all-fan-out-applies-in-milestone-9.md:158` (Run-all on a runner).

## Why

**Persona: developer.** A developer runs `terragrunt run-all` as a discovery
job on an OpenDustpan runner. Unit `b` reads outputs of unit `a`. If the apply
of `b` starts before the apply of `a` succeeded, `b` reads outputs that are
not there yet. Terragrunt applies in dependency order, and the developer
expects the same order on a runner. This change starts the apply of a unit
only after the apply of each unit that it depends on succeeded, for change
orders that discovery makes.

The user path this change must make work:

1. **API.** A person asks for the apply with
   `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/apply`.
2. **API.** The developer reads the change order with
   `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`. The apply
   of each unit that waits shows `waiting` and the units it waits for.
3. **E2e.** A real runner applies a chain `a`, `b`, `c` in that order.
4. **Docs page.** The developer follows `docs/guides/terragrunt-run-all.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The apply of a unit waits for a slow dependency. | The apply of the unit shows `waiting` and names the units it waits for. This is not an error. | `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` |
| The edges of an attach have a cycle. | The attach fails with `changeorder.ErrInvalid` and names the units of the cycle (run-all-on-runner-discovery). | `terragrunt find --json --dag --dependencies` |

Evidence for the claims above:

- No change order package exists on main. Proof: `ls pkg/changeorder` fails with "No such file or directory".
- ADR 190 decision 10 says: "The apply jobs of one change order run with no order between them." ADR 401 decision 7 changes it for change orders that discovery makes.

## What Changes

- The operation `changeorder.apply` starts the apply of a unit of a change
  order with a discovery job only when the apply of each unit that it
  depends on succeeded. The units with no dependency start at once.
- The transaction of `ObserveJob` that records a succeeded apply finds the
  units whose dependencies all succeeded. The operation `changeorder.sync`
  starts their apply jobs with the idempotency keys of ADR 190 decision 10.
- The apply of a unit that waits shows `waiting` and the units it waits for.
- A change order with no discovery job keeps no order between its apply
  jobs.

Out of scope:

- The storage of the edges and the refusal of a cycle
  (run-all-on-runner-discovery).
- The dependents of a failed unit (failure-in-one-unit).
- Local run-all and run-all in the CI of a team (ADR 304 decision 4).

Depends on:

- The change order core of ADR 190 and ADR 196. It is not on main, and no
  OpenSpec change builds it yet.
- run-all-on-runner-discovery.
- run-all-on-runner-fanout-plan-apply-jobs.

## Usability

Where the path still costs the person time or surprises them:

- A long chain applies one unit at a time. The change order view shows which
  unit waits for which.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The jobs API declares its start path. (`internal/api/jobs/routes.go:245`, `jobsPath`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 401: Run-all on runners discovers units, orders applies and skips dependents** (owner-tagged (all decisions)).

- Decisions that apply: 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The operation `changeorder.apply` starts the apply of a unit only after the apply of each unit that it depends on succeeded."
- Quote: "This rule applies only to change orders that discovery makes. The apply jobs of every other change order keep no order between them, as ADR 190 decision 10 says."
- Effect: the change builds the ordered start of decision 7.
- Conflict: none.

**ADR 190: Change orders: an object above jobs** (owner-tagged: decision 5).

- Decisions that apply: 10 (changed), 11 (current).
- Changed by: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365 and 401.
- Quote: "The apply jobs of one change order run with no order between them."
- Quote: "So a retry after a crash gives one apply job for each unit."
- Quote: "The operation reads the job and applies `changeorder.Store.ObserveJob`."
- Effect: ADR 401 changes the first quote for change orders that discovery makes. The idempotency keys and `ObserveJob` stay, so a lost operation starts no second apply job.
- Conflict: none.

**ADR 304: Native run-all: fan-out applies in milestone 9** (owner-tagged (all decisions)).

- Decisions that apply: 10 (changed).
- Changed by: ADR 310 changes decision 8; ADR 401 changes decisions 6 and 10. Chain to the end: ADR 310, ADR 401.
- Current rule: this ADR, with ADR 310 and ADR 401.
- Quote: "No code lands before the project owner accepts RFC 115."
- Effect: the owner accepted RFC 115 on 2026-12-05 (ADR 401), so the gate is met.
- Conflict: none.

## Open questions

The owner decides the goal and the exit test of milestone 9 (open owner question 1 of RFC 145). ADR 416 decision 4 ends the discovery job that this draft builds. Decides: the owner.

Questions considered and answered:

- Is the order strict? Yes. The apply of a unit starts only after the apply of each unit it depends on succeeded (ADR 401 decision 7).
- Does the order apply to every change order? No. Only to change orders that discovery makes (ADR 401 decision 7).
- What happens to the dependents of a failed apply? They end `skipped` (ADR 401 decision 8). failure-in-one-unit builds it.
- Does a unit whose plan has no change hold back its dependents? No. Such a unit has no apply job (ADR 190 decision 10, as ADR 365 refined it), so there is no apply to wait for, and its dependents treat it as done. Terragrunt also runs the dependents of a unit with no change. The PM reports this reading to the owner with the change.
- Is a new route or a retry route needed? No. The apply route of ADR 197 decision 5 starts the operation. A retry is a new plan revision (ADR 401 decision 8, ADR 191).
