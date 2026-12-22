Issue: #4100.

**Do not schedule this draft.** Its design (a discovery job, a change order that the server makes and `skipped` applies) ended with ADR 416 decision 4, which supersedes ADR 401 decision 8. ADR 429 decision 4 (owner, 2026-12-19) says that this change gets a new version for the new exit test, or that the lead withdraws it. Step 7 of the new exit test does not name the runner. We read it as one operation over 3 units on a runner, because ADR 429 decision 2 says that the test follows ADR 416 (one operation, one job, one environment). ADR 416 decision 5 keeps a multi-workspace operation disabled until a later owner decision (question 2 of [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md)). See [native Terragrunt](../operation-terragrunt/proposal.md). The text below records the earlier design.

Exit test: step 7 of the exit test in `docs/adr/0429-the-exit-test-of-milestone-9-for-one-environment-per-operation.md` (A failure in one unit).

## Why

**Persona: developer.** A developer runs `terragrunt run-all` as a discovery
job on an OpenDustpan runner over 3 units, and the apply of one unit fails.
The developer needs the failure contained: the units that depend on the
failed unit must not apply against outputs that are not there, and the units
with no such dependency must apply. The developer needs one record that says
which unit failed and which units it held back, and one way to retry.

The user path this change must make work:

1. **API.** A person asks for the apply with
   `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/apply`.
2. **API.** The developer reads the change order with
   `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`. The failed
   unit shows `failed`. Each dependent shows `skipped`, with the failed unit
   and its job. The change order is `partially-applied`.
3. **API.** The developer fixes the code and attaches a new plan revision
   with `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/revisions`.
4. **Docs page.** The developer follows the failure section of
   `docs/guides/terragrunt-run-all.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The apply of a unit fails. | The apply of that unit is `failed` with the reason and its job. The unit has no new state version. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| A unit depends on a failed unit. | The apply of that unit is `skipped`. The reason names the failed unit and its job. No apply job of that unit started. | `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/revisions` with a new plan revision |

Evidence for the claims above:

- The change order core exists on main and has no `skipped` apply. Proof: `ls pkg/changeorder` lists `changeorder.go`, and `rg -i skipped pkg/changeorder` prints nothing.
- The jobs API declares the job path. Proof: `internal/api/jobs/routes.go:255` declares `jobsPath`.

## What Changes

- When the apply of a unit of a change order with a discovery job fails, the
  store marks the apply of each unit that depends on it, directly or through
  other units, `skipped`, in the same transaction. The reason names the
  failed unit and its job. No apply job of a skipped unit starts.
- A start failure of the apply of a unit counts as a failed apply for its
  dependents. The reason names the unit and the start failure.
- A skipped apply counts as an apply that ended and did not succeed. So the
  change order ends `partially-applied` through `jobs-ended-some-failed`.
- The change order API shows `skipped` and the failed unit and job.
- A retry is a new plan revision through the existing attach route.

Out of scope:

- The order of the apply jobs (run-all-on-runner-dependency-gated-apply).
- The cause fields on history and audit entries (record-names-cause).
- A crash of a runner and a lost lease: the job model handles them (ADR 100,
  ADR 130), and the change order follows the job (ADR 190 decision 11).
- Local run-all and run-all in the CI of a team (ADR 304 decision 4).

Depends on:

- The change order core of ADR 190 and ADR 196. It is on main in
  `pkg/changeorder` (the archived changes change-order-core,
  change-order-core-store and change-order-core-api).
- run-all-on-runner-dependency-gated-apply, which ADR 429 decision 4 withdrew.

## Usability

Where the path still costs the person time or surprises them:

- A partial apply changed real infrastructure in the units that applied. The
  guide says that a retry is a new plan revision of the same change order,
  which plans each unit again against its current state.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The jobs API declares the job path. (`internal/api/jobs/routes.go:255`, `jobsPath`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 401: Run-all on runners discovers units, orders applies and skips dependents** (owner-tagged (all decisions)).

- Decisions that apply: 8 (superseded by ADR 416).
- Changed by: ADR 416 supersedes decisions 1, 2, 4, 5 and 8; ADR 428 changes decision 3. Chain to the end: ADR 416, ADR 427, ADR 428, ADR 429, ADR 434.
- Current rule: this ADR, with ADR 416, 428.
- Quote: "That apply ends `skipped`, with a reason that names the failed unit and its job."
- Quote: "A skipped apply is an apply that ended and did not succeed, so the change order ends `partially-applied` through `jobs-ended-some-failed` (ADR 190 decisions 7 and 8)."
- Quote: "A retry is a new plan revision of the same change order, under ADR 191."
- Effect: the earlier design builds decision 8.
- Conflict: yes. ADR 416 decision 4 (owner) supersedes decision 8: Terragrunt handles partial failures.

**ADR 190: Change orders: an object above jobs** (owner-tagged: decision 5).

- Decisions that apply: 7 (current), 8 (current), 10 (changed), 11 (current).
- Changed by: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365 and 401.
- Quote: "| `partially-applied` | Each apply job ended. At least one succeeded, and at least one did not. |"
- Quote: "Each start failure of the apply of a unit makes the apply of that unit `failed`, with the reason, and the store records it with `ObserveJob` as an apply that ended (ADR 196 decision 1)."
- Effect: a skipped apply ends like a start failure: it ended and did not succeed.
- Conflict: none.

**ADR 304: Native run-all: fan-out applies in milestone 9** (owner-tagged (all decisions)).

- Decisions that apply: 5 and 10 (superseded by ADR 416).
- Changed by: ADR 310, ADR 401, ADR 416 (supersedes decisions 5 and 10), ADR 429. Chain to the end: ADR 310, ADR 401, ADR 416, ADR 427, ADR 428, ADR 429, ADR 434.
- Current rule: this ADR, with ADR 310, 401, 416, 429.
- Quote: "Each unit applies in its own apply job, with its own state version and its own history entry."
- Quote: "No code lands before the project owner accepts RFC 115."
- Effect: the owner accepted RFC 115 on 2026-12-05 (ADR 401), so the gate is met. ADR 416 then ended the fan-out.
- Conflict: yes. ADR 416 (owner) supersedes decision 5.

## Open questions

1. How a multi-workspace operation covers members with different pools, identities and credential references (RFC 145 question 2). On 2026-12-20 the owner accepted the member set of option 2B and option 3B of the [research note](../../../docs/research/rfc-145-multi-workspace-token-and-approval.md), but not the rule that each member has the same pool, identity and credential references. No ADR records the answer yet, so ADR 416 decision 5 keeps the operation disabled. Decides: the owner.
2. Whether this change gets a new version for step 7, or is withdrawn (ADR 429 decision 4). Decides: the lead.

The owner answered question 1 of RFC 145 on 2026-12-19: milestone 9 keeps its goal and gets a new exit test (ADR 429). The answers below belong to the earlier design.

Questions considered and answered:

- What happens to the units that do not depend on the failed unit? They apply (ADR 401 decision 8).
- What happens to the dependents? Their apply ends `skipped`, with a reason that names the failed unit and its job (ADR 401 decision 8).
- What is the state of the change order? `partially-applied` (ADR 401 decision 8, ADR 190 decisions 7 and 8).
- What if every apply fails or is skipped? The change order also ends `partially-applied` only when at least one apply succeeded. With no success, `jobs-ended-some-failed` still applies, as ADR 190 decision 8 gives for every change order. This change does not change the table.
- How does a person retry? With a new plan revision of the same change order (ADR 401 decision 8, ADR 191). There is no retry route.
- What happens on a runner crash? The job model ends the job (ADR 100, ADR 130), and `ObserveJob` records it (ADR 190 decision 11). A failed job then skips its dependents as any failed apply.
- Does a start failure skip the dependents? Yes. ADR 190 decision 10 makes it a failed apply, and decision 8 of ADR 401 applies to each failed apply.
