Issue: #4100.

**Do not schedule this draft.** ADR 416 decision 4 ends the discovery job and the shim that this draft builds. The exit test step of ADR 304 that it names stays in force until the owner decides the goal of milestone 9 (open owner question 1 of [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md)). See [native Terragrunt](../operation-terragrunt/proposal.md). The text below records the earlier design.

Exit test: `docs/adr/0304-native-run-all-fan-out-applies-in-milestone-9.md:158` (Run-all on a runner).

## Why

**Persona: developer.** A developer runs `terragrunt run-all` as a discovery
job on an OpenDustpan runner (run-all-on-runner-discovery). The discovery job
writes a change order with revision 1. The developer wants each unit to plan
in its own plan job, and later to apply in its own apply job, with its own
lock, state version and history entry. This change connects the change order
that discovery makes to the plan jobs and the apply jobs of the change order
core. It adds no new route and no new error code.

The user path this change must make work:

1. **API.** The discovery job attaches revision 1. The change order core
   starts one plan job for each unit, under the author.
2. **API.** The developer reads the plan jobs with
   `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`.
3. **API.** A reviewer approves. A person asks for the apply with
   `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/apply`.
   The core starts one apply job for each unit whose plan has a change.
4. **E2e.** A real runner runs 3 plan jobs and 3 apply jobs. Each apply job
   writes one state version and one history entry of its own unit.
5. **Docs page.** The developer follows `docs/guides/terragrunt-run-all.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The author has no `unit:run-plan` on a unit. | The plan of that unit is `failed` with the reason `denied`, and the record names the missing action. The change order is `plan-failed`. | `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` |
| The plan of a unit is stale at the apply. | The apply job of that unit ends `failed` with the reason `plan-stale`, and it changed nothing. | `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/revisions` with a new plan revision |

Evidence for the claims above:

- The jobs API start route exists on main. Proof: `internal/api/jobs/routes.go:245` declares `jobsPath`.
- `job.Spec` holds one unit for each job. Proof: `pkg/job/job.go:302`, `type Spec struct`.
- No change order package exists on main. Proof: `ls pkg/changeorder` fails with "No such file or directory".

## What Changes

- The attach of revision 1 by a discovery job starts the plan jobs through
  the change order core, one plan job for each unit, under the author of the
  change order. The plan jobs need `unit:run-plan` of the author on each
  unit. The token of the discovery job starts no job by itself.
- The apply request of a person starts the apply jobs through the change
  order core, one apply job for each unit whose plan has a change. Each apply
  job names the stored plan of the plan job of the same unit.
- An e2e test over 3 units shows the fan-out with a real runner.

Out of scope:

- The discovery job, the limit of its token and its refusals (run-all-on-runner-discovery).
- The order of the apply jobs (run-all-on-runner-dependency-gated-apply).
- The result of a failed unit for its dependents (failure-in-one-unit).
- The cause fields on history and audit entries (record-names-cause).
- The proof that no apply starts before the request of a person
  (review-holds).
- Local run-all and run-all in the CI of a team (ADR 304 decision 4).

Depends on:

- The change order core of ADR 190 and ADR 196 (`pkg/changeorder`, its store,
  `changeorder.plan` and `changeorder.apply`). It is not on main, and no
  OpenSpec change builds it yet.
- run-all-on-runner-discovery.

## Usability

Where the path still costs the person time or surprises them:

- The developer tracks one plan job and one apply job for each unit under one
  change order. The change order view lists them in one place.
- A developer who expects `terragrunt run-all apply` to apply at once sees a
  change order that waits for a review. The guide says this in its first
  lines.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The jobs API declares its start path. (`internal/api/jobs/routes.go:245`, `jobsPath`)
- `job.Spec` holds one unit for each job. (`pkg/job/job.go:302`, `type Spec struct`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 401: Run-all on runners discovers units, orders applies and skips dependents** (owner-tagged (all decisions)).

- Decisions that apply: 3 and 4 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The plan jobs of the revision still need `unit:run-plan` of the author on each unit."
- Quote: "The requesting principal becomes the author of the change order."
- Effect: the plan jobs run under the author, never under the token of the discovery job.
- Conflict: none.

**ADR 304: Native run-all: fan-out applies in milestone 9** (owner-tagged (all decisions)).

- Decisions that apply: 5 (current), 6 (changed).
- Changed by: ADR 310 changes decision 8; ADR 401 changes decisions 6 and 10. Chain to the end: ADR 310, ADR 401.
- Current rule: this ADR, with ADR 310 and ADR 401.
- Quote: "The shim makes one job for each Terragrunt unit."
- Quote: "Each unit applies in its own apply job, with its own state version and its own history entry."
- Quote: "No code lands before the project owner accepts RFC 115."
- Effect: the owner accepted RFC 115 on 2026-12-05 (ADR 401), so the gate is met. The change makes the fan-out of decision 5.
- Conflict: none.

**ADR 190: Change orders: an object above jobs** (owner-tagged: decision 5).

- Decisions that apply: 5 (current), 9 (changed), 10 (changed).
- Changed by: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365 and 401.
- Quote: "A **plan job** for each unit of each plan revision: a runner job with the operation `plan`."
- Quote: "The spec of an apply job names the stored plan (`pln-`) of the plan job of the same unit in the approved revision, in the new field `job.Spec.Plan`."
- Quote: "That operation starts one apply job for each unit whose plan has a change (ADR 213 decision 3), with the idempotency key `<change order ID>/<revision>/<unit ID>/apply`."
- Effect: the fan-out uses the plan jobs, the apply jobs, the stored plan check and the idempotency keys of the core. This change adds no copy of them.
- Conflict: none.

**ADR 197: Change order actions, routes and audit entries** (not owner-tagged).

- Decisions that apply: 2 (current), 5 (current).
- Changed by: ADR 210; ADR 222 changes decisions 5 and 6; ADR 229 changes decision 6; ADR 230 changes decisions 5 and 6.
- Current rule: this ADR, with ADR 210, 222, 229 and 230.
- Quote: "| `changeorder:apply` | each unit | Ask for the apply of an approved change order. The apply jobs also need `unit:run-apply` or `unit:run-destroy` on each unit (ADR 103 decision 8). |"
- Effect: the apply request uses the existing route and action.
- Conflict: none.

**ADR 196: Change order ports, errors, fences and conformance suites** (not owner-tagged).

- Decisions that apply: 7 (current), and the table of start failures.
- Changed by: ADR 222 changes decisions 1 and 5; ADR 230 changes decisions 1 and 5. Chain to the end: ADR 222, ADR 230.
- Current rule: this ADR, with ADR 222 and 230.
- Quote: "| `identity.ErrDenied` | The unit plan or the apply of that unit is `failed` with the reason `denied`, and the record names the missing action. |"
- Effect: an author with no `unit:run-plan` on a unit gets a failed unit plan with the reason `denied`. This change adds no new error code.
- Conflict: none.

## Open questions

The owner decides the goal and the exit test of milestone 9 (open owner question 1 of RFC 145). ADR 416 decision 4 ends the discovery job that this draft builds. Decides: the owner.

Questions considered and answered:

- Does the fan-out need a new route or a new error code? No. The core starts the jobs (ADR 190 decisions 5 and 10), and its sentinels and start failures cover the errors (ADR 196).
- Under which principal do the plan jobs run? Under the author, with `unit:run-plan` of the author on each unit (ADR 401 decision 4).
- Does a failed apply stop the other applies? No. ADR 401 decision 8 decides it, and failure-in-one-unit builds it.
- Does a unit with no change get an apply job? No (ADR 190 decision 10, as ADR 365 refined it).
- How does an apply job bind to its plan? With `job.Spec.Plan` and the dispatch check of ADR 190 decision 9.
