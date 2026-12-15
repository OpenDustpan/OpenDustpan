---
version: 4
---
Issue: #4100.

**Do not schedule this draft.** ADR 416 decision 4 ends the discovery job and the shim that this draft builds. The exit test step of ADR 304 that it names stays in force until the owner decides the goal of milestone 9 (open owner question 1 of [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md)). See [native Terragrunt](../operation-terragrunt/proposal.md). The text below records the earlier design.

Exit test: `docs/adr/0304-native-run-all-fan-out-applies-in-milestone-9.md:170` (The review holds).

## Why

**Persona: developer.** A developer runs `terragrunt run-all` as a discovery
job on an OpenDustpan runner, over many stacks and workspaces. The developer
and the reviewer need one reviewed change: no unit applies before an eligible
person approves the change order and a person asks for the apply. The
discovery job, its token and the runner must not be able to approve or to
apply on their own.

The user path this change must make work:

1. **API.** The discovery job makes the change order and revision 1, and the
   plan jobs run (run-all-on-runner-discovery,
   run-all-on-runner-fanout-plan-apply-jobs). No apply job exists.
2. **API.** A reviewer approves revision 1 with
   `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/reviews`.
3. **API.** A person asks for the apply with
   `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/apply` and
   the digest of revision 1. Only then do the apply jobs start.
4. **Docs page.** The developer follows the section "The review holds" of
   `docs/guides/terragrunt-run-all.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The person asks for the apply before the approval. | 409 for `changeorder.ErrNotApproved`. The text names the change order and its state. No apply job starts. | `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/reviews` by an eligible approver |
| The requester of the discovery job tries to approve. | 403 for `changeorder.ErrSelfApproval`. The requester is the author of the change order. | `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/reviews` by another eligible approver |
| The apply request names the digest of an old revision. | 409 for `changeorder.ErrPlanChanged`. The text names the current revision. | `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` to read the current digest |
| The discovery job token calls the apply route, the reviews route or the jobs start route for an apply job. | 403 with the missing action and the unit. The audit entry has the outcome `denied`. | `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` |

Evidence for the claims above:

- No change order package exists on main. Proof: `ls pkg/changeorder` fails with "No such file or directory".
- The jobs API declares the job path. Proof: `internal/api/jobs/routes.go:245` declares `jobsPath`.
- The audit API reads the entries. Proof: `internal/api/audit/routes.go:49` declares `/api/audit/entries`.

## What Changes

- No new route, action, error code or command. The review of the change order
  core (ADR 190, ADR 196, ADR 197) holds for a change order that discovery
  made. This change proves it with hostile tests and an e2e step, and
  documents it.
- The apply jobs of a change order that discovery made start only through the
  durable operation `changeorder.apply`, after a person asks for the apply on
  an approved revision with the existing apply route and `changeorder:apply`.
- The token of a discovery job is the token of the starting principal,
  limited to one create and the attaches of revisions of the change order of
  this job (ADR 401 decision 3). So it cannot approve, ask for the apply or
  start an apply job. Each try is denied and audited.
- The requester of the discovery job is the author, so the rule against a
  self approval of ADR 196 applies to the requester.
- A new plan revision after the approval needs a new approval. An apply
  request with the old digest fails.

Out of scope:

- Discovery and the change order of revision 1 (run-all-on-runner-discovery).
- The plan jobs and the apply jobs (run-all-on-runner-fanout-plan-apply-jobs).
- The order of the applies (run-all-on-runner-dependency-gated-apply).
- The result of a failed unit (failure-in-one-unit).
- A new approval type, a second approval or a gate on the job start. The
  change order owns the approvals of its jobs (ADR 190 decision 6).
- Local run-all and run-all in the CI of a team (ADR 304 decision 4).

Depends on:

- The change order core of ADR 190 and ADR 196 (`pkg/changeorder`, its store
  and the change order API of ADR 197). It is not on main, and no OpenSpec
  change builds it yet.
- run-all-on-runner-discovery.
- run-all-on-runner-fanout-plan-apply-jobs.
- approval-defaults-take-effect-live, task 2.1. On main, `startsOnRunner`
  refuses an apply, so the jobs start route of an apply job gets
  `unit:run-apply` (tasks 1.1 and 1.4) only after task 2.1 of that change
  lifts the refusal. Task 2.1 lifts it for an OpenTofu workspace only, so
  tasks 1.1 and 1.4 use an OpenTofu workspace.

## Usability

Where the path still costs the person time or surprises them:

- A developer who expects `terragrunt run-all apply` to apply at once sees a
  change order that waits for a review. The guide says this in its first
  lines, and the section "The review holds" gives the two calls in order.
- The requester cannot approve their own run. The error names the route that
  another approver uses.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The jobs API declares its start path. (`internal/api/jobs/routes.go:245`, `jobsPath`)
- The audit API lists and reads the entries. (`internal/api/audit/routes.go:49` and `:50`)
- No change order core exists. (`ls pkg/changeorder` fails)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 401: Run-all on runners discovers units, orders applies and skips dependents** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 4 (current), 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A discovery job has no stored grant."
- Quote: "The requesting principal becomes the author of the change order."
- Quote: "The operation `changeorder.apply` starts the apply of a unit only after the apply of each unit that it depends on succeeded."
- Effect: the requester is the author. The apply jobs start only through `changeorder.apply`. The token of a discovery job is the token of the starting principal, limited to the change order of this job, so it cannot approve, ask for the apply or start a job.
- Conflict: none.

**ADR 304: Native run-all: fan-out applies in milestone 9** (owner-tagged (all decisions)).

- Decisions that apply: 6 (changed).
- Changed by: ADR 310 changes decision 8; ADR 401 changes decisions 6 and 10. Chain to the end: ADR 310, ADR 401.
- Current rule: this ADR, with ADR 310 and ADR 401.
- Quote (ADR 401 decision 3, which changes decision 6): "The token can create that change order one time, and it can attach revisions to it. It can do nothing else."
- Quote: "The runner is never the author, so ADR 191 decision 2 stays as it is."
- Effect: the hostile tests prove "nothing else" for the approve, the apply and the job start, with a starter whose grants allow each of them.
- Conflict: none.

**ADR 190: Change orders: an object above jobs** (owner-tagged: decision 5).

- Decisions that apply: 6 (current), 10 (changed).
- Changed by: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365 and 401.
- Quote: "A change order in `approved` does not apply on its own. A principal asks for the apply (ADR 197)."
- Quote: "The store then checks in one transaction that the change order is `approved` and that the request names the digest of the current revision."
- Effect: the change adds no gate. It proves that this check holds for a change order that discovery made.
- Conflict: none.

**ADR 197: Change order actions, routes and audit entries** (not owner-tagged).

- Decisions that apply: 2 (changed), 5 (current).
- Changed by: ADR 210; ADR 222 changes decisions 5 and 6; ADR 229 changes decision 6; ADR 230 changes decisions 5 and 6.
- Current rule: this ADR, with ADR 210, 222, 229 and 230.
- Quote: "| `changeorder:apply` | each unit | Ask for the apply of an approved change order. The apply jobs also need `unit:run-apply` or `unit:run-destroy` on each unit (ADR 103 decision 8). |"
- Quote: "`403` for `ErrSelfApproval`, `ErrNotAuthor`,"
- Effect: the change uses the existing apply route and its status codes. ADR 210 gives the path under `/api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`.
- Conflict: none.

Open questions: The owner decides the goal and the exit test of milestone 9 (open owner question 1 of RFC 145). ADR 416 decision 4 ends the discovery job that this draft builds. Decides: the owner.

Questions considered and answered:

- Does fan-out need a new apply request route or a new command? No. ADR 197 decision 5 has the apply route, and ADR 190 decision 10 says that apply is a request of a person.
- Does fan-out need a gate on the job start? No. The change order owns the approvals of its jobs (ADR 190 decision 6), and only `changeorder.apply` starts the apply jobs.
- Can the discovery token approve or apply? No. It has no stored grant. Its token is the token of the starting principal, limited to one create and the attaches of revisions of the change order of this job (ADR 401 decision 3, owner, 2026-12-05).
- What authority does the token of a discovery job have? The project owner decided it on 2026-12-05 ("115 Q1 as proposed lgtm"). ADR 401 decision 3 records the answer.
- Can the requester approve? No. The requester is the author (ADR 401 decision 4), and an author approval fails with `ErrSelfApproval` (ADR 196).
- What happens after a new revision? The approval binds to the digest of a revision. An apply request with the old digest fails (ADR 190 decision 10).
