---
version: 4
---
Issue: #4100.

**Do not schedule this draft.** ADR 416 decision 4 ends the discovery job and the shim that this draft builds. The exit test step of ADR 304 that it names stays in force until the owner decides the goal of milestone 9 (open owner question 1 of [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md)). See [native Terragrunt](../operation-terragrunt/proposal.md). The text below records the earlier design.

Exit test: `docs/adr/0304-native-run-all-fan-out-applies-in-milestone-9.md:158` (Run-all on a runner).

## Why

**Persona: developer.** A developer whose team already uses Terragrunt runs
`terragrunt run-all apply` as a job on an OpenDustpan runner. The developer
wants one reviewed change for all the units, not one process that applies all
of them. The first step is a discovery job: it finds the Terragrunt units and
their dependencies, and it writes one change order with revision 1. A tree
that is too large, or that holds a unit of another namespace, stops before the
change order exists, with an error that names the count, the limit and the
path.

The user path this change must make work:

1. **API.** The developer starts a discovery job with
   `POST /api/dustpan/v1/namespaces/{namespace}/jobs`. The body names the
   kind `discovery`, the code location, the directory, the runner pool and
   the profile.
2. **Runner.** The runner claims the phase. The launcher runs
   `terragrunt find --json --dag --dependencies`, then `tofu init` and
   `tofu workspace show` in each unit, in the job sandbox.
3. **API.** The shim step creates the change order with revision 1 through
   the change order API, with the job token. The developer is the author.
4. **API.** The developer reads the change order and its units with
   `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`.
5. **Docs page.** The developer follows `docs/guides/terragrunt-run-all.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The run has more than 100 units. | The discovery job ends `failed` with the code `run.discovery-refused`. The text names the count, the limit 100 and the path of the run. No change order exists. | `terragrunt find --json --dag --dependencies` in a smaller directory |
| A unit names a workspace of another namespace. | The discovery job ends `failed` with the code `run.discovery-refused`. The text names the unit path and its namespace. No change order exists. | `tofu workspace show` in the unit path |
| A unit names a workspace that does not exist. | The attach fails. The discovery job ends `failed`. The text names the unit path, the workspace name and the call that makes the workspace. | `POST /api/v2/organizations/{organization}/workspaces` |
| The discovery step runs longer than the step timeout. | The discovery job ends `failed` with the reason of a step timeout. The job shows the effective timeout. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| The starter can read a discovered unit and cannot author it. | The attach fails with 403. The discovery job ends `failed`. The text names the unit. No revision is attached. | `GET /api/dustpan/v1/me/grants` |
| The starter cannot read a discovered unit. | The attach fails with 400 and `changeorder.invalid`, the same answer as an unknown unit. The discovery job ends `failed`. | `GET /api/dustpan/v1/me/grants` |
| A second create of the change order of one discovery job. | The create answers 409 with `changeorder.discovery-exists` and names the job. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| The caller lacks `namespace:start-run-all`. | The start answers 403 with `access.denied` and starts no job. | `GET /api/dustpan/v1/me/grants` |
| The Terragrunt directory escapes the source snapshot. | The launcher refuses the step with the code `run.discovery-refused` and reads no file outside the snapshot. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |

Evidence for the claims above:

- The jobs API start route exists on main. Proof: `internal/api/jobs/routes.go:245` declares `jobsPath = "/api/dustpan/v1/namespaces/{namespace}/jobs"`.
- `job.Spec` has a unit and no kind on main. Proof: `pkg/job/job.go:302` (`type Spec struct`) has the field `Unit identity.Object` and no kind field.
- No change order package exists on main. Proof: `ls pkg/changeorder` fails with "No such file or directory".
- The TFE-compatible API makes a workspace. Proof: `internal/api/tfe` declares `POST /api/v2/organizations/{organization}/workspaces`.

## What Changes

- `job.Spec` gets a kind: unit job or discovery job. Only the NEW
  constructor `job.NewDiscoverySpec` makes a spec with no unit. Every other
  path keeps the unit check.
- The jobs API start route accepts the kind `discovery` with a code location,
  a directory, a runner pool and a profile.
- The NEW action `namespace:start-run-all`, on the namespace, starts and
  cancels a discovery job. Each built-in role with `unit:run-plan` gets it,
  except `agent-tools`. `admin` and `site-administrator` keep it. No
  housekeeping role gets it (ADR 401 decision 3, owner, 2026-12-05).
- An agent principal cannot start a discovery job. The jobs API, the token
  rule and the change order create each refuse it alone, with a denied
  audit entry.
  `job:read` on the namespace reads a discovery job.
- The token of a discovery job has no stored grant. It acts as the starting
  principal, with the grants of that principal. The server limits it to the
  namespace of the job and to the change order of this job: one create, and
  attaches to that change order. The token rule of a unit job has the same
  shape, with a limit to the unit. The discovery token gets no unit action,
  also not the output and secret reads that a unit job token passes through.
- A partial unique index on the discovery job ID of the change orders table
  allows one change order for each discovery job, also for two parallel
  creates. A second create fails with the NEW sentinel
  `changeorder.ErrDiscoveryOrderExists`.
- At the create and at each attach, the server checks `changeorder:author`
  of the starting principal on each discovered unit. A unit that the starter
  cannot author refuses the attach, and the error names the unit.
- The launcher runs `terragrunt find --json --dag --dependencies` and, in
  each unit, `tofu init` and `tofu workspace show`, in the job sandbox.
- The shim refuses a run with more than 100 units, or with a unit of another
  namespace, before the attach, with the NEW code `run.discovery-refused`.
- The shim creates the change order and revision 1 with the job token. The
  change order records the discovery job. Revision 1 holds the units and the
  dependency edges between them. The server refuses an edge list with a
  cycle.
- The server resolves each workspace name to the stable unit ID in the
  attach transaction and stores the ID only.
- The server takes the discovery job ID only from the job token, never from
  the body. The handler refuses a body with a job ID field, and the service
  reads the ID only from the principal.
- Only a discovery job token can send `discoveredUnits` and `edges`. The
  handler and the service each refuse them from any other caller.
- The discovery step uses the step timeout. No code constant holds a count
  or a time.
- The runner protocol type `protocol.Assignment` gets the NEW field `Kind`.
  A discovery phase has the kind `discovery`, no unit and the assignment
  version 2, so an old runner does not claim it.
- The start body of the jobs API gets the NEW field `profile`, for a
  discovery start only. The starter needs `profile:open` on the namespace,
  and the profile must be in the namespace of the job.

Out of scope:

- The plan jobs and the apply jobs of the change order
  (run-all-on-runner-fanout-plan-apply-jobs).
- The order of the apply jobs (run-all-on-runner-dependency-gated-apply).
- The result of a failed unit for its dependents (failure-in-one-unit).
- The cause fields on history and audit entries (record-names-cause).
- Local run-all and run-all in the CI of a team (ADR 304 decision 4).

Depends on: `change-order-core`, `change-order-core-store`, `change-order-core-api`.

- The change order core of ADR 190 and ADR 196: `pkg/changeorder` (the
  change `change-order-core`), its store and the conformance suite
  `pkg/changeorder/changeordertest` (the change `change-order-core-store`),
  and `internal/changeordersvc` with the change order API
  `internal/api/changeorders` of ADR 197 (the change `change-order-core-api`).
  None of the three is on main: `ls pkg/changeorder` fails.
- This change is not ready. It stays not ready until the three changes of
  the change order core are merged on main. No task of this change starts
  before that.
- The core create with the units is the attach of revision 1 (ADR 196 and
  ADR 401 decision 4). The attach route for later revisions comes with the
  changes of ADR 191. This change does not need it.

## Usability

Where the path still costs the person time or surprises them:

- A developer who expects `terragrunt run-all` to apply at once sees a change
  order that waits for a review. The guide says this in its first lines.
- A unit with no workspace stops the whole discovery. The error names the one
  call that makes the workspace.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The jobs API declares its start path. (`internal/api/jobs/routes.go:245`, `jobsPath`)
- `job.Spec` holds one unit for each job. (`pkg/job/job.go:302`, `type Spec struct`)
- `job.Location` holds the connection, the repository, the ref, the directory and the revision. (`pkg/job/job.go:266`, `type Location struct`)
- The launcher opens its copy targets with `os.OpenRoot`. (`pkg/launcher/copy.go:34`)
- A job token is limited to the unit of its job, and the normal authorizer then checks the grants of the starting principal. (`pkg/identity/jobtoken_rule.go`, `NewJobUnit`)
- `namespace:start-sweep` allows the start and the cancel of a sweep with one action on the namespace. (`pkg/identity/identity.go:599`, `ActionNamespaceStartSweep`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 401: Run-all on runners discovers units, orders applies and skips dependents** (owner-tagged (all decisions)).

- Decisions that apply: 1 to 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The launcher runs `terragrunt find --json --dag --dependencies` on the source snapshot of the discovery job."
- Quote: "Only the constructor of a discovery job leaves the unit empty."
- Quote: "The server limits the token to the namespace of the job and to the change order of this job."
- Quote: "At the create and at each attach, the server checks `changeorder:author` of the starting principal on each discovered unit."
- Quote: "A new action starts and cancels a discovery job: `namespace:start-run-all`, on the namespace."
- Quote: "The change order and revision 1 are the record of the discovery. There is no new runner protocol message and no separate discovery record."
- Quote: "The server resolves the name to the stable unit ID in the attach transaction and stores the ID only."
- Quote: "The shim refuses a run with more than 100 units before the attach."
- Quote: "Revision 1 stores the dependency edges that discovery found, between units of the revision."
- Effect: the change builds decisions 1 to 6 and the edge storage and cycle refusal of decision 7. The ordered start of decision 7 is in run-all-on-runner-dependency-gated-apply. The token has no stored grant.
- Conflict: none.

- Quote: "creates the change order of this job and attaches revision 1"
- Quote: "This rule applies only to change orders that discovery makes. The apply jobs of every other change order keep no order between them, as ADR 190 decision 10 says."
- Effect: the core create with the units writes revision 1. The job ID comes only from the job token. Only a discovery job token sends discovered units and edges.

**ADR 196: Change order ports, errors, fences and conformance suites** (not owner-tagged).

- Decisions that apply: 2 (current).
- Changed by: ADR 222 and ADR 230 change decisions 1 and 5. Chain to the end: ADR 222, ADR 230.
- Current rule: this ADR, with ADR 222 and 230.
- Quote: "Create stores o in planning with revision 1"
- Effect: the create of the core writes revision 1. This change uses it as the attach of revision 1. The attach route for later revisions comes with the changes of ADR 191.
- Conflict: none.

**ADR 304: Native run-all: fan-out applies in milestone 9** (owner-tagged (all decisions)).

- Decisions that apply: 6 (changed), 7 (current), 10 (changed).
- Changed by: ADR 310 changes decision 8; ADR 401 changes decisions 6 and 10. Chain to the end: ADR 310, ADR 401.
- Current rule: this ADR, with ADR 310 and ADR 401.
- Quote: "It is the only job kind with no unit."
- Quote: "The shim lives in the runner and the launcher. It uses only the change order API."
- Quote: "No code lands before the project owner accepts RFC 115."
- Effect: the owner accepted RFC 115 on 2026-12-05 (ADR 401), so the gate is met. The shim uses only the change order API.
- Conflict: none.

**ADR 197: Change order actions, routes and audit entries** (not owner-tagged).

- Decisions that apply: 2 (current), 5 (current).
- Changed by: ADR 210; ADR 222 changes decisions 5 and 6; ADR 229 changes decision 6; ADR 230 changes decisions 5 and 6.
- Current rule: this ADR, with ADR 210, 222, 229 and 230.
- Quote: "| `changeorder:author` | each unit | Create a change order, attach a revision, and close it as an author. The plan jobs also need `unit:run-plan`. |"
- Effect: the server checks `changeorder:author` of the starter on each unit, as this decision says. ADR 401 does not change it.
- Conflict: none.

**ADR 190: Change orders: an object above jobs** (owner-tagged: decision 5).

- Decisions that apply: 3 (extended).
- Changed by: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365 and 401.
- Quote: "A unit of another namespace fails with `changeorder.ErrInvalid`. Each plan revision holds 1 to 100 units, and each unit one time."
- Effect: the attach checks stay as a second layer behind the refusals of the shim.
- Conflict: none.

**ADR 103: Job gates, actions and audit entries** (not owner-tagged).

- Decisions that apply: 8 (changed).
- Changed by: ADR 401 changes decision 8. Chain to the end: ADR 401.
- Quote: "The object of a job action is the unit of the job."
- Effect: for a discovery job, ADR 401 makes the namespace the object of each job action: `namespace:start-run-all` to start and cancel, `job:read` to read.
- Conflict: none.

## Open questions

The owner decides the goal and the exit test of milestone 9 (open owner question 1 of RFC 145). ADR 416 decision 4 ends the discovery job that this draft builds. Decides: the owner.

Questions considered and answered:

- Where does discovery run? On the runner, in the job sandbox (ADR 401 decision 1).
- Is there a discovery record or a new runner message? No. The change order and revision 1 are the record (ADR 401 decision 4).
- How does the shim map a unit to a workspace? `tofu init` and `tofu workspace show`. The server stores the stable unit ID only (ADR 401 decision 5).
- What are the limits? More than 100 units, or a unit of another namespace, is refused before the attach. The step timeout applies, with no code constant (ADR 401 decision 6).
- Which edges does revision 1 store? Only the edges between units of the revision (ADR 401 decision 7 and its consequences).
- What authority does the token of a discovery job have? No stored grant: the authority of the starting principal, limited to the namespace and to the change order of this job, with a check of `changeorder:author` on each unit (ADR 401 decision 3).
- Which action starts, cancels and reads a discovery job? `namespace:start-run-all` and `job:read`, on the namespace (ADR 401 decision 3).
- Which route writes revision 1? The core create with the units (ADR 196 decision 2, ADR 401 decision 4). The attach route for later revisions comes with the changes of ADR 191.
- Where does the discovery job ID come from? Only from the job token, never from the body (ADR 401 decision 3).
- Who can send `discoveredUnits` and `edges`? Only a discovery job token (ADR 401 decision 7).
- Who is the author of the change order? The principal that requested the discovery job (ADR 304 decision 6, ADR 401 decision 4).
- Does the TFE-compatible API adapter change? No (ADR 304 decision 7).
