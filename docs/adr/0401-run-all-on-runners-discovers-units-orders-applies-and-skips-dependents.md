# 401. Run-all on runners discovers units, orders applies and skips dependents

Status: accepted · 2026-12-05. Decisions 1, 2, 4, 5 and 8 superseded by ADR 416. Records the decision of the project owner of 5 December 2026 on RFC 115

Changed by:

- ADR 416 supersedes decisions 1, 2, 4, 5 and 8: Terragrunt owns discovery, order and failure handling. Decisions 3, 6 and 7 stay in force.
- ADR 428 changes decision 3: a job token may also make the two start-up organization reads of OpenTofu. They go to the organization of the job only.

Changes:

- Changes ADR 304 decision 6: the discovery job kind, and the token of a discovery job has no grant on the namespace. It is the token of the starting principal.
- Changes ADR 304 decision 10: RFC 115 answers the open points of the shim.
- Extends ADR 190 decision 3: a revision that discovery makes holds the dependency edges between its units.
- Changes ADR 103 decision 8: the object of a job action on a discovery job is the namespace of the job.
- Changes ADR 190 decision 10: dependency order and `skipped` dependents for change orders that discovery makes.

## Context

ADR 304 decides that, on OpenDustpan runners, a shim turns
`terragrunt run-all` into one job for each Terragrunt unit, under a change
order, started by a discovery job. It left the open points to
[RFC 115](../rfc/0115-terragrunt-run-all-fan-out-on-runners.md): unit
discovery, the dependency order, and a failure in one unit. ADR 304 says:
"No code lands before the project owner accepts RFC 115."

RFC 115 gives the options of each point, a proposal (items 1 to 7) and five
open questions with a recommendation each. On 5 December 2026 the project
owner answered: "all approved as recommended". Later on the same day, the
owner kept question 1 (the grant of a discovery job) open: "I'm not entirely sure. Let's think about it some more (what does discovery do, and is this really not covered by any existing permissions?)".
The PM proposed an answer from existing permissions: no stored grant, the
token of the starting principal, and a new start action. The owner answered:
"115 Q1 as proposed lgtm" (owner, 2026-12-05). So the answers to the open
questions are 1 (as proposed), 2b, 3b, 4b and 5a. The proposal items are
A1, B3, C1, R1, D1, S1, W1, E1, N1, T2, F1 and G1. Option K1 (the grant on
the namespace) is refused: a grant of `changeorder:author` on the
namespace covers units that the starter cannot author. So it makes the
token wider than its principal.

## Decision

1. **Discovery runs on the runner, in the job sandbox (owner, 2026-12-05).**
   The launcher runs `terragrunt find --json --dag --dependencies` on the
   source snapshot of the discovery job. Terragrunt evaluates code of the
   repository, so the discovery step has the same sandbox as any step. The
   server runs no code of the repository. (RFC 115 option A1.)
2. **The discovery job is a job kind with its own constructor (owner,
   2026-12-05).** `job.Spec` gets a kind: unit job or discovery job. Only
   the constructor of a discovery job leaves the unit empty. It sets the
   namespace and the source. Every other constructor keeps the unit check.
   The four operations of ADR 100 decision 3 do not change. (Option B3.)
3. **A discovery job has no stored grant. Its token is the token of the
   starting principal, with a narrower limit (owner, 2026-12-05).** The
   token of a discovery job works like every other job token. It acts as
   the principal that started the job, and it adds no action. The normal
   authorizer checks each call with the grants of that principal. The
   server limits the token to the namespace of the job and to the change
   order of this job. The token can create that change order one time, and
   it can attach revisions to it. It can do nothing else. A unit job token
   has the same shape with a limit to the unit of the job. A call outside
   the limit fails closed, and the server writes the denial to the audit
   log. (RFC 115 question 1, as proposed.)
   - **The server checks the author on each unit.** At the create and at
     each attach, the server checks `changeorder:author` of the starting
     principal on each discovered unit. This is ADR 197 decision 2
     unchanged. A unit that the starter cannot author refuses the attach.
     The error names the unit.
   - **A new action starts and cancels a discovery job:
     `namespace:start-run-all`, on the namespace.** It follows
     `namespace:start-sweep`, which allows the start and the cancel of a
     sweep with one action (ADR 164). The action is in the data family.
     A principal holds it only through a stored grant of a role, as every
     action.
   - **Who holds it (owner, 2026-12-05).** Each built-in role with
     `unit:run-plan` gets it, the same roles that get `changeorder:author`
     (ADR 197 decision 3). `admin` and `site-administrator` keep it, as
     they keep every other data action. There is no hidden exception.
   - **No housekeeping role holds it (owner, 2026-12-05).** A housekeeping
     role is granted on `@server` for one purpose, and it holds only the
     actions of that purpose. This is the scope of ADR 394 decision 4.
   - **A grant on `@server` follows the installation setting.** A principal
     with `site-administrator` on `@server` can start a discovery job in a
     namespace when `access.installationGrantsReachNamespaces` is `true`.
     When the setting is `false`, the server denies the start.
   - **`agent-tools` does not hold it (owner, 2026-12-05).** This is a
     named exception: `agent-tools` holds `unit:run-plan`, but not this
     action. Dusty proposes a change order only through the path of ADR 402,
     where a person approves it. Three more layers stop an agent, and each layer stops it
     alone:
     - The jobs API refuses a discovery start by a principal of the kind
       agent before the job exists.
     - The token rule refuses a discovery token whose starter is an agent.
     - The change order create keeps its refusal of an agent principal,
       with `ErrAgentDenied`.

     Each layer writes a denied audit entry and has its own hostile test.
   - **`job:read` on the namespace allows reading a discovery job,** its
     logs and its state. A discovery job has no unit, so the namespace is
     the object of each job action on it.
   - The action gives no authority on a unit. Without `changeorder:author`
     on a unit, the start action does not let a principal put that unit in
     a change order.
   - The namespace service principal holds `unit:run-plan` through a code
     rule of the server, not through a role. So it does not get
     `namespace:start-run-all`.
4. **A jobs API call starts the discovery job, and the launcher writes the
   change order (owner, 2026-12-05).** A person or a script starts a
   discovery job in a namespace with a code location, a directory, a runner
   pool and a profile. The requesting principal becomes the author of the
   change order. The plan jobs of the revision need `unit:run-plan` of the
   author on each unit. The jobs API checks `namespace:start-run-all` on the
   namespace (decision 3). The shim step calls the change order API with
   the job token: it creates the change order of this job and attaches
   revision 1 with the discovered units. The token has the authority of
   decision 3 only. The change order and revision 1 are the
   record of the discovery. There is no new runner protocol message and no
   separate discovery record. The phase then ends with `Finish`. (Options
   C1 and R1.)
5. **The workspace of each unit comes from OpenTofu, and the server stores
   the stable unit ID only (owner, 2026-12-05).** The shim runs `tofu init`
   and `tofu workspace show` in each unit. This reads the workspace name of
   the `cloud` block exactly as OpenTofu reads it, and adds no dependency.
   The server resolves the name to the stable unit ID in the attach
   transaction and stores the ID only. A name with no workspace refuses the
   attach. The error names the unit path, the workspace name and the call
   that makes the workspace. The server makes no workspace. (Question 2,
   answer b. Options D1, S1 and W1.)
6. **The shim refuses a run above the limits before the attach (owner,
   2026-12-05).** The shim refuses a run with more than 100 units before
   the attach. The error names the count, the limit 100 and the path of the
   run. The shim refuses a run with a unit of another namespace before the
   attach. The error names the unit path and its namespace. The discovery
   step uses the step timeout, whose effective value the API shows. There
   is no code constant for the count or the time. The attach checks of ADR
   190 decision 3 stay as a second layer. (Question 5, answer a. Options
   E1, N1 and T2.)
7. **A change order that discovery makes applies in dependency order
   (owner, 2026-12-05).** Revision 1 stores the dependency edges that
   discovery found, between units of the revision. The operation
   `changeorder.apply` starts the apply of a unit only after the apply of
   each unit that it depends on succeeded. An attach with a cycle in its
   edges fails. This rule applies only to change orders that discovery
   makes. The apply jobs of every other change order keep no order between
   them, as ADR 190 decision 10 says. (Question 3, answer b. Option F1.)
8. **The dependents of a failed unit end `skipped` (owner, 2026-12-05).**
   When the apply of a unit fails, the apply of each unit that depends on
   it, directly or through other units, does not start. That apply ends
   `skipped`, with a reason that names the failed unit and its job. The
   units with no such edge apply. A skipped apply is an apply that ended
   and did not succeed, so the change order ends `partially-applied`
   through `jobs-ended-some-failed` (ADR 190 decisions 7 and 8). A retry is
   a new plan revision of the same change order, under ADR 191. (Question
   4, answer b. Option G1.)

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- Terragrunt `find` and `run --all`: discovery from the files, one process
  for each unit, dependency order, and dependents that do not run after a
  failure unless the user sets `--queue-ignore-errors`. Decisions 1, 7 and 8.
- Atlantis `execution_order_group` and `depends_on`: "Can't apply your
  project unless you apply its dependencies." Decision 7.
- Spacelift stack dependencies: "the chain 'breaks' and all subsequent runs
  will be cancelled", and units at the same level are not touched.
  Decision 8.
- HCP Terraform Stacks lists a limit of 100 components for each stack in
  its beta version. Decision 6.

## Consequences

- RFC 115 has the status accepted and links this ADR.
- This ADR meets the gate of ADR 304 ("No code lands before the project
  owner accepts RFC 115") for decisions 1 to 8. The changes of milestone 9
  can start when their dependencies are on main.
- ADR 304 decision 6 no longer gives the token a grant on the namespace.
  ADR 197 does not change: its decision 2 is the check on each unit.
- The action catalog gets `namespace:start-run-all`. The built-in roles
  with `unit:run-plan` get it, except `agent-tools`. `admin` and
  `site-administrator` keep it. No housekeeping role gets it. This is a
  security change: each layer of the token limit, of the agent refusal and
  of the check on each unit gets its own hostile test.
- The exit test of milestone 9, step 6, has its result: the failed unit has
  a failed apply job and no new state version, its dependents end
  `skipped`, and the other units apply.
- Terragrunt excludes dependencies outside the run by default. So revision
  1 stores only the edges between its own units. A dependency outside the
  run is not applied by the run.
- The apply of a unit has a new end value, `skipped`. The review view and
  the change order API show it with its reason.
- The OpenSpec changes run-all-on-runner-discovery,
  run-all-on-runner-fanout-plan-apply-jobs,
  run-all-on-runner-dependency-gated-apply, failure-in-one-unit,
  record-names-cause and review-holds follow these decisions.

