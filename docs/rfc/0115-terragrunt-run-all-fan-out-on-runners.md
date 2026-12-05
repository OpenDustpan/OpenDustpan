---
rfc: 115
title: Terragrunt run-all fan-out on runners
status: accepted
created: 2026-11-01
adr: 401
---

# RFC 115. Terragrunt run-all fan-out on runners

Status: accepted (ADR 401). ADR 304 decides that, on OpenDustpan runners, a shim turns
`terragrunt run-all` into one job for each Terragrunt unit, under a change
order, started by a discovery job. This RFC holds the open points of that
shim (ADR 304 decision 10). It is the design work of milestone 9. ADR 304
says: "No code lands before the project owner accepts RFC 115."

## Problem

ADR 304 gives the frame of the shim. It does not say how the shim finds the
units, how a person starts it, what the runner reports, how a Terragrunt
unit becomes a unit of OpenDustpan, in which order the applies run, what a
failure in one unit does, or which limits apply.

The facts on `main` (commit `9ee7e2b40`):

- **A job has exactly one unit.** `job.Spec.Unit` is "the unit reference,
  with the stable unit ID set" (`pkg/job/job.go:302-305`). No job kind has
  no unit. ADR 304 decision 6 asks for one: the discovery job.
- **A job has no kind field.** The model has four operations, `plan`,
  `apply`, `destroy` and `refresh` (`pkg/job/job.go:170-193`, ADR 100
  decision 3), two purposes, none and `drift-check`
  (`pkg/job/job.go:204-219`), and two executors, `write-back` and `runner`
  (`pkg/job/job.go:221-236`). None of them can express "find the units".
- **No change order code exists.** `rg -l '^package changeorder' .` finds
  no file. ADRs 190 to 198 specify `pkg/changeorder`, but no part of it is
  on `main`. The shim "uses only the change order API" (ADR 304 decision
  7), so the change order work comes first.
- **The runner protocol carries one unit or a sweep.** `Assignment.Unit` is
  "the unit reference of a phase, as a string, or empty for a sweep"
  (`pkg/runner/protocol/protocol.go:378-401`). A step ends with an exit
  code and a log hash (`StepEnd`, `protocol.go:549-557`). A phase ends with
  `succeeded` and a message (`Finish`, `protocol.go:567-570`). A step can
  leave output files of a kind (`Output`, `protocol.go:447-452`). No
  message carries a list of units.
- **The local and CI paths work.** `docs/guides/terragrunt.md` and the e2e
  tests `e2e/terragrunt_local_test.go`, `e2e/local_run_all_docs_test.go`
  and `e2e/terragrunt_ci_test.go` drive `terragrunt run --all` against one
  workspace for each unit. The guide makes each workspace before the run and
  names it in the `cloud` block of each unit.
- **No package outside the e2e suite knows Terragrunt.** `rg -il terragrunt
  pkg internal cmd` finds only two test files.

The limits that the decisions already set:

- A plan revision holds 1 to 100 units, all in the namespace of the change
  order (ADR 190 decision 3). A change across namespaces is two change
  orders: a one-way door.
- A unit is in at most 16 change orders that are not terminal. A namespace
  has at most 1,000 (ADR 190 decision 12).
- "The apply jobs of one change order run with no order between them"
  (ADR 190 decision 10). The ADR 190 open questions ask if they follow the
  dependency edges between units (ADR 153).
- A change order in which at least one apply succeeded and at least one did
  not ends `partially-applied` (ADR 190 decision 7).
- `changeorder:author` has the object "each unit" (ADR 197 decision 2).
  ADR 304 decision 6 gives the discovery job one grant of it "on that
  namespace", with a condition on the job-ID claim.
- The server makes the job token when the launcher asks for step
  credentials (ADR 386). It acts for the principal that started the job (ADR 100 decision
  20).

Who it affects: a team that already uses Terragrunt and wants its runs on
OpenDustpan runners with one review. A team that does not use Terragrunt
uses a change order directly (ADR 304 decision 2). The local and CI paths do
not change (ADR 304 decision 4).

## Options

Each open point has its options, with "do nothing". Cost is the work and the
risk. Gain is what the user gets.

### A. Where discovery runs

- **A0. Do nothing.** No shim. A team uses `terragrunt run --all` locally
  or in its CI, or makes a change order by hand. Cost: none. Gain: none.
  Milestone 9 is not met (ADR 304 decision 3).
- **A1. On the runner, in the job sandbox.** The launcher runs
  `terragrunt find --json --dag --dependencies` on the source snapshot of
  the job. Cost: a Terragrunt binary in the runner image. Terragrunt
  evaluates HCL functions, so discovery runs code of the repository and
  needs the same sandbox as any step (ADRs 136 and 137). Gain: the server
  runs no code of the repository. The decision that "the shim lives in the
  runner and the launcher" (ADR 304 decision 7) holds.
- **A2. On the server.** The server reads the repository and parses the
  Terragrunt files. Cost: an HCL parser dependency, and the server runs or
  emulates functions of untrusted configuration. It contradicts ADR 304
  decision 7. Gain: no runner for discovery.
- **A3. On the client.** The user or the CI sends the unit list through the
  API. Cost: each team writes its own discovery script. The server cannot
  show that the list matches the code. Gain: no Terragrunt on the runner.

### B. The job kind of the discovery job and its grant

ADR 304 decision 6 decides that the discovery job is a job kind with no
unit, and that its token holds one stored grant. The options are about the
shape in code.

- **B0. Do nothing.** No discovery job. Cost: the shim cannot exist.
- **B1. A fifth operation `discover`.** Cost: it changes ADR 100 decision 3
  ("Four tool-neutral operations"), which ADR 304 does not change. Every
  switch on `Operation` gets a case that has no unit. Gain: a small diff.
- **B2. A new purpose `discovery`.** Cost: a purpose today selects the
  phase list of an operation (`pkg/job/job.go:204`). A discovery job has no
  operation, so the purpose has nothing to change. Gain: a small diff.
- **B3. A job kind field with a constructor.** `job.Spec` gets a kind:
  unit job or discovery job. Only the constructor of a discovery job leaves
  the unit empty. It sets the namespace and the source. Every other
  constructor keeps the unit check. Cost: one new field, one constructor,
  conformance cases in `jobtest`, and a runner phase that has a namespace
  and no unit. Gain: the type system keeps "one job, one unit" for every
  other kind, and ADR 100 decision 3 does not change.

For the grant, the options are:

- **K1. As ADR 304 decision 6 says.** The store writes one grant row in
  the transaction of the job start: holder the job principal, role
  `changeorder:author`, object the namespace, condition the job-ID claim.
  The store ends it in the transaction of the job end. Cost: a grant on a
  namespace for an action whose object ADR 197 lists as "each unit".
  Gain: a user can list, audit and revoke it, as the rules ask.
- **K2. A grant for each discovered unit.** Cost: the units are not known
  when the server makes the token (ADR 386). Gain: the object matches ADR 197.
- **K3. No grant, a token scope only.** Cost: a permission that is not a
  stored grant. It contradicts ADR 304 decision 6. Not a real option.

### C. How a person starts the wrapper job, and what the runner reports

Creation:

- **C0. Do nothing.** The same as A0.
- **C1. A call to the jobs API.** A person or a script starts a discovery
  job in a namespace with a code location, a directory, a runner pool and a
  profile, as for a job of a unit. The requesting principal becomes the
  author of the change order (ADR 304 decision 6). Cost: one new request
  shape on the jobs API. Gain: scriptable and visible. It works from the
  docs.
- **C2. A run trigger on a code location (ADR 267).** A push starts the
  discovery job. Cost: a trigger kind with no unit. Who is the requesting
  principal of a push is an extra question. Gain: no manual start.
- **C3. A wrapper setting on one "root" unit.** Cost: the discovery job has
  no unit (ADR 304 decision 6), so a root unit is a fake unit. Gain: none
  over C1.

Report:

- **R1. The launcher calls the change order API with the job token.** The
  shim step creates the change order of this job and attaches revision 1
  with the discovered units. ADR 304 decision 6 gives the token exactly
  this power. The change order and its revision are the record of the
  discovery. The phase then ends with `Finish`. Cost: the launcher gets an
  HTTP client of the change order API. Gain: no new protocol message and no
  second record. The server checks each unit in the same transaction as
  any revision attach.
- **R2. The runner reports a unit list in the runner protocol, and the
  server makes the change order.** Cost: the server becomes an actor that
  creates a change order, with no person behind the write. A new protocol
  message. ADR 304 decision 6 then gives a grant that nothing uses. Gain:
  the launcher needs no API client.
- **R3. A separate discovery record.** The server stores the unit list as
  its own object, and a later step makes the change order. Cost: a second
  object that holds the same facts as the revision, with its own
  retention, audit and access rules. Gain: a preview before the change
  order exists. The revision already gives this preview: no plan job
  applies anything.

### D. How the change order names a discovered unit

The change order stores a unit reference "with its stable unit ID set"
(ADR 190 decision 3). ADR 362 decision 1: "Every stored reference to an
entity uses the stable ID of the entity when a user can rename the entity,
or delete and recreate it. A name is a label for people only."

The source of the workspace name:

- **D0. Do nothing.** Not possible with a shim: the revision needs units.
- **D1. The name in the `cloud` block of the unit.** The shim reads the
  workspace name that the unit itself names. Cost: the launcher must render
  the generated `cloud` block. That needs an HCL parser (a new dependency,
  which needs the owner) or one `tofu init` and `tofu workspace show` for
  each unit (one server call for each unit). Gain: one source of truth. The
  plan job writes to the workspace that the review shows.
- **D2. A map file in the repository.** The team writes the path of each
  unit and its workspace. Cost: a second place to keep in step with the
  `cloud` blocks. A wrong line points the review at the wrong workspace.
  Gain: no parser.
- **D3. A naming rule.** The workspace name is the unit path, with `/`
  replaced. Cost: a hidden rule. A team with other names cannot use it.
  Gain: no parser and no file.

The stored form:

- **S1. The server resolves the name to the stable unit ID in the attach
  transaction, and stores the ID only.** A rename of the workspace after
  the attach keeps the change order. A delete and recreate does not reach
  a new workspace. Cost: none beyond the rule. Gain: ADR 362 holds.
- **S2. Store the name.** It contradicts ADR 362 and ADR 190 decision 3.
  Not a real option.

A Terragrunt unit with no workspace yet:

- **W1. Refuse the revision.** The error names the unit path, the
  workspace name, and the call that makes the workspace. Cost: one step
  for the user before the first run. Gain: no automatic action. The guide
  already makes each workspace first.
- **W2. Create the workspace.** Cost: an automatic create of a unit from
  code that a review has not seen. It needs `namespace` rights that the
  discovery grant does not hold. Gain: one step less.

### E. Limits

- **E0. Do nothing.** The change order limits apply: more than 100 units
  fail at the attach with `changeorder.ErrLimit` or
  `changeorder.ErrInvalid`.
- **E1. Refuse above 100 units, before the attach.** The limit is the
  limit of a plan revision. The error names the count and the limit. Cost:
  a large tree must split its run (for example with
  `--queue-include-dir`). Gain: one limit, one source.
- **E2. Split into several change orders.** Cost: several reviews for one
  command. Dependency edges across change orders have no rule. Gain: no
  refusal.
- **E3. Raise the limit of a plan revision.** Cost: it changes ADR 190
  decision 3 and the review view of ADR 194. Gain: large trees in one
  review.

A unit in another namespace (another `organization` in its `cloud` block):

- **N1. Refuse the revision.** The error names the unit. It follows the
  one-way door of ADR 190 decision 3.
- **N2. One change order for each namespace.** Cost: one wrapper job
  writes in many namespaces, and its grant covers one namespace only.

Time:

- **T1. A code constant.** Cost: a hidden value. Gain: none over T2.
- **T2. The step timeout of the discovery step.** The step has a timeout
  like any step (`pkg/runner/protocol/protocol.go:440`). The API shows the
  effective value. Cost: none. Gain: the operator sees and sets it like
  other steps.

### F. Dependency order of the apply jobs

- **F0. Do nothing: no order.** ADR 190 decision 10 as it is. Cost: a unit
  that reads the outputs of another unit can apply before that unit, and
  fail or apply old values. Gain: no change.
- **F1. Ordered apply starts.** Revision 1 stores the dependency edges
  that discovery found. The operation `changeorder.apply` starts the apply
  of a unit only after the apply of each unit that it depends on
  succeeded. A cycle refuses the attach. Cost: it changes ADR 190 decision
  10 (an ADR and the owner). Edges in the revision. Gain: the order that
  `terragrunt run --all` gives.
- **F2. One change order for each level of the graph.** Cost: one review
  for each level, which contradicts "one review for many units". Gain: no
  change to ADR 190.
- **F3. Refuse a tree with dependencies.** Cost: most real trees have
  them. Gain: no change to ADR 190.

All options keep a limit that Terragrunt has too: the plan of a dependent
unit reads the outputs of its dependency at plan time. When the dependency
applies a change of an output, that plan is old. ADR 191 decision 7 (stale
plans) is the place for a later rule.

### G. A failure in one unit

- **G0. Do nothing.** Every other apply job runs. Cost: with F1, a
  dependent unit applies after its dependency failed. Gain: no change.
- **G1. Skip the dependents, run the others.** The apply of each unit
  that depends on the failed unit, directly or through others, does not
  start. Its apply ends `skipped`, with the reason that names the failed
  unit and its job. Units with no such edge apply. The change order ends
  `partially-applied` (ADR 190 decision 7). Cost: a new end value for the
  apply of a unit. Gain: the default of Terragrunt, and the smallest blast
  radius.
- **G2. Stop all applies that did not start.** Cost: independent units
  stay behind for no reason. Gain: simple.
- **G3. Roll back the units that applied.** Cost: OpenTofu has no roll
  back. A new apply of the old code is a new change and needs a review.
  Not a real option.

## Proposal

The author prefers these options. The project owner decides each open
question below. Nothing here decides security semantics: the grant, the
token reach and the sandbox stay as ADR 304, ADR 386 and ADRs 136 and 137
say, and the questions ask the owner where a point is open.

1. **A1: discovery on the runner, in the job sandbox.** ADR 304 decision 7
   already puts the shim in the runner and the launcher. Terragrunt
   evaluates code of the repository, and the runner is the place for
   untrusted code. Terragrunt has a command for this:
   `terragrunt find --json --dependencies --dag` lists each unit with its
   path and its dependencies, with dependencies first [1].
2. **B3 and K1: a job kind field, and the grant as ADR 304 decision 6
   says.** B3 keeps "one job, one unit" in the type for every other kind,
   and keeps ADR 100 decision 3. K1 is the decided grant. The open point is
   only its object (question 1).
3. **C1 and R1: a jobs API call starts the wrapper job. The launcher writes
   the change order with the job token.** The change order and its first
   revision are the record and the preview of the discovery. No second
   record and no new runner message. The plan jobs of the revision start
   as the author, so they need `unit:run-plan` of the requesting principal
   on each unit (ADR 197 decision 2). A unit that the principal cannot plan
   fails as for any change order.
4. **D1, S1 and W1: the name from the `cloud` block, stored as the stable
   unit ID, and a refusal for a missing workspace.** One source of truth,
   ADR 362 holds, and no automatic create. The way to read the name (a
   parser or `tofu workspace show`) is question 2.
5. **E1, N1 and T2: 100 units, one namespace, the step timeout.** The
   limits are the limits of a change order, so a run fails before any plan
   job, with the count and the limit in the error.
6. **F1: ordered apply starts.** Terragrunt, Atlantis and Spacelift all
   apply a dependency before its dependents [2][3][4]. It changes ADR 190
   decision 10 (question 3).
7. **G1: skip the dependents, run the others.** Terragrunt does not run a
   unit whose dependency failed, unless the user sets
   `--queue-ignore-errors` ("Continue processing Units even if a
   dependency fails") [2]. In Spacelift "the chain 'breaks' and all
   subsequent runs will be cancelled", and units at the same level are not
   touched [4]. Question 4.

Benchmarks:

| Product | Discovery | One unit per run | Order | A failure |
| --- | --- | --- | --- | --- |
| Terragrunt `run --all` [1][2] | `terragrunt find` from the files | yes, one process for each unit | dependency order, no limit on parallel units by default | dependents do not run, unless `--queue-ignore-errors` |
| Atlantis [3] | auto-discovery or a list in `atlantis.yaml` | yes, one project | `execution_order_group` and `depends_on`, "Can't apply your project unless you apply its dependencies." | `abort_on_execution_order_fail` stops the later groups |
| Spacelift stack dependencies [4] | each stack has its own configuration | yes, one stack | dependents wait for the run of their dependency | "the chain breaks", siblings run |
| HCP Terraform Stacks [5] | components in the configuration | one deployment | the graph of components | per deployment |

The HCP Terraform Stacks overview lists a limit of 100 components for each
stack in its beta version [5]. This is the same order as the limit of 100
units for each plan revision.

### Sources

1. Terragrunt, `find` command:
   https://docs.terragrunt.com/reference/cli/commands/find/
2. Terragrunt, `run` command (`--all`, `--parallelism`,
   `--queue-ignore-errors`):
   https://docs.terragrunt.com/reference/cli/commands/run/
3. Atlantis, repo-level `atlantis.yaml` (`execution_order_group`,
   `depends_on`, `abort_on_execution_order_fail`):
   https://www.runatlantis.io/docs/repo-level-atlantis-yaml.html
4. Spacelift, stack dependencies:
   https://docs.spacelift.io/concepts/stack/stack-dependencies
5. HCP Terraform, Stacks overview:
   https://developer.hashicorp.com/terraform/cloud-docs/stacks

## Open questions

The project owner decides each question. Each question has its context, the
options with their costs, and the recommendation of the author.

1. **The object of the grant of a discovery job.** Context: ADR 304
   decision 6 gives the token of a discovery job one stored grant,
   `changeorder:author` "on that namespace", with a condition on the
   job-ID claim. ADR 197 decision 2 lists the object of
   `changeorder:author` as "each unit". When the server makes the token (ADR
   386), it does not know the units yet. Options: (a) a namespace grant as ADR 304
   decision 6 says, and ADR 197 gets a "Changed by" item for this one
   case: cost, one action with two object kinds. (b) a unit grant for each
   discovered unit, made after discovery: cost, the token must change while
   the job runs, and the server writes grants from runner output. (c) a
   new action `changeorder:discover` on the namespace: cost, a new action
   name in the catalog. Recommendation: (a), because it is the owner's
   decision as written and the job-ID condition and the end at the job end
   limit it. The plan jobs still check `unit:run-plan` of the author on
   each unit.
2. **How the shim reads the workspace of a unit.** Context: a revision
   needs the stable unit ID of each unit (ADR 190 decision 3, ADR 362). The
   workspace name is in the `cloud` block that a `generate` block of each
   unit writes. Options: (a) parse the generated `cloud` block in the
   launcher: cost, an HCL parser as a new dependency, which needs the
   owner. (b) run `tofu init` and `tofu workspace show` in each unit: cost,
   one init and one server call for each unit, at most 100. (c) a map file
   in the repository: cost, a second source that can drift from the
   `cloud` blocks. (d) a naming rule from the unit path: cost, a hidden
   rule. In each case the server resolves the name to the stable unit ID in
   the attach transaction, stores the ID only, and refuses a name with no
   workspace, with the call that makes it. Recommendation: (b), because it
   adds no dependency and reads the name exactly as OpenTofu reads it.
3. **Ordered apply starts in a change order.** Context: ADR 190 decision
   10 says that "the apply jobs of one change order run with no order
   between them". Terragrunt applies a dependency before its dependents.
   Options: (a) no order: cost, a unit that reads outputs of another unit
   can apply first, and fail or use old values. (b) revision 1 stores the
   dependency edges from discovery, `changeorder.apply` starts the apply of
   a unit only after each dependency applied, and an attach with a cycle
   fails: cost, an ADR that changes ADR 190 decision 10, and edges in the
   revision. (c) one change order for each level of the graph: cost, many
   reviews for one command. Recommendation: (b), for change orders that
   discovery makes. Other change orders keep no order until a person asks.
4. **A failure in one unit.** Context: ADR 304 exit test step 6 asks for
   "the result that RFC 115 decides". A change order ends
   `partially-applied` when some applies failed (ADR 190 decision 7).
   Options: (a) every other apply runs: cost, with ordered starts a
   dependent applies after its dependency failed. (b) the dependents of
   the failed unit do not start, each with the end value `skipped` and a
   reason that names the failed unit and its job. The others apply. The
   change order ends `partially-applied`: cost, one new end value for the
   apply of a unit. (c) no apply starts after the first failure: cost,
   independent units wait for no reason. Recommendation: (b). It is the
   default of Terragrunt and of Spacelift, and it limits the blast radius.
   A retry is a new plan revision of the same change order, under the
   rules of ADR 191.
5. **The limits of one run.** Context: a plan revision holds at most 100
   units of one namespace (ADR 190 decision 3). The change
   `run-all-on-runner-discovery` proposes 200 units and 300 seconds as
   code constants. Options: (a) refuse above 100 units and refuse a unit
   of another namespace, before the attach, with the count, the limit and
   the unit path in the error. The discovery step uses the step timeout,
   whose effective value the API shows: cost, a large tree splits its run.
   (b) split a large run into several change orders: cost, several reviews
   and edges across change orders with no rule. (c) raise the limit of a
   revision: cost, a change of ADR 190 decision 3 and of the review view
   (ADR 194). Recommendation: (a). One limit with one source, and no hidden
   constant.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The proposal writes in one namespace only: the discovery job, its grant, the change order and its jobs. The shim refuses a unit of another namespace.

## Outcome

Accepted on 2026-12-05 as [ADR 401](../adr/0401-run-all-on-runners-discovers-units-orders-applies-and-skips-dependents.md). The project owner
answered: "all approved as recommended". Later on the same day, the owner
kept question 1 open: "I'm not entirely sure. Let's think about it some more (what does discovery do, and is this really not covered by any existing permissions?)". The PM then proposed an answer, and the owner
answered: "115 Q1 as proposed lgtm" (owner, 2026-12-05). So the proposal
items 1 to 7 stand, except the grant K1 of item 2, and the open questions
have these answers:

1. **As proposed.** The token of a discovery job has no stored grant. It is
   the token of the starting principal, limited to the namespace of the job
   and to the change order of this job. The server checks the
   `changeorder:author` of the starter on each discovered unit at the create
   and at each attach. A new action, `namespace:start-run-all` on the
   namespace, starts and cancels the job (ADR 401 decision 3). ADR 197
   decision 2 does not change. The reason for the refusal of K1: a grant
   of `changeorder:author` on the namespace covers units that the starter
   cannot author. So it makes the token wider than its principal.
2. **(b)** The shim runs `tofu init` and `tofu workspace show` in each unit.
   The server stores only the stable unit ID (ADR 401 decision 5).
3. **(b)** Revision 1 stores the dependency edges. An apply starts only after
   its dependencies applied. This applies only to change orders that
   discovery makes, and it changes ADR 190 decision 10 (ADR 401 decision 7).
4. **(b)** The dependents of a failed unit end `skipped`, with a reason that
   names the failed unit. The other units apply. The change order ends
   `partially-applied` (ADR 401 decision 8).
5. **(a)** A run with more than 100 units, or with a unit of another
   namespace, is refused before the attach. The error names the count, the
   limit and the path (ADR 401 decision 6).

ADR 401 also answers one question that this RFC did not ask: the jobs API
checks `namespace:start-run-all` on the namespace to start and to cancel a
discovery job, and `job:read` on the namespace to read it.
