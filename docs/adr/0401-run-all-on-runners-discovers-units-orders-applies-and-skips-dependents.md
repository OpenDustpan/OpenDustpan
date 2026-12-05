# 401. Run-all on runners discovers units, orders applies and skips dependents

Status: accepted · 2026-12-05. Records the decision of the project owner of 5 December 2026 on RFC 115

Changes:

- Changes ADR 304 decision 6: the discovery job kind.
- Changes ADR 304 decision 10: RFC 115 answers the open points of the shim.
- Extends ADR 190 decision 3: a revision that discovery makes holds the dependency edges between its units.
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
owner kept question 1 (the grant of a discovery job) open: "I'm not entirely sure. Let's think about it some more (what does discovery do, and is this really not covered by any existing permissions?)". So the
answers to the open questions are 2b, 3b, 4b and 5a, and question 1 has no
answer. The proposal items are A1, B3, C1, R1, D1, S1, W1, E1, N1, T2, F1
and G1. Option K1 (the grant) is not decided.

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
3. **Not decided: the authority of a discovery job.** The project owner
   did not answer question 1 of RFC 115 (the grant of the token of a
   discovery job). This ADR records no grant and no start action for a
   discovery job. The first open question below holds them. The number of
   this decision stays, so that the other decisions keep their numbers.
4. **A jobs API call starts the discovery job, and the launcher writes the
   change order (owner, 2026-12-05).** A person or a script starts a
   discovery job in a namespace with a code location, a directory, a runner
   pool and a profile. The requesting principal becomes the author of the
   change order. The plan jobs of the revision need `unit:run-plan` of the
   author on each unit. The shim step calls the change order API with the
   job token: it creates the change order of this job and attaches revision
   1 with the discovered units. The authority that lets the token make
   these calls, and the action that the jobs API checks for the start, are
   open (decision 3). The change order and revision 1 are the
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
  owner accepts RFC 115") for decisions 1, 2 and 4 to 8. The changes of
  milestone 9 can start when their dependencies are on main. A change that
  touches the token of a discovery job, its grant or the start of a
  discovery job waits for the answer to the first open question.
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

## Open questions

- What authority does a discovery job have, and which action and which
  object does the jobs API check to start, to read and to cancel it? This
  is question 1 of RFC 115 together with the start action. ADR 304
  decision 6 gives the token one grant of `changeorder:author` "on that
  namespace". ADR 197 decision 2 lists the object of `changeorder:author`
  as "each unit". ADR 103 decision 8 gives each job action the unit of the
  job as its object, and a discovery job has no unit. The project owner
  asked: "I'm not entirely sure. Let's think about it some more (what does discovery do, and is this really not covered by any existing permissions?)". It is security semantics, so the project owner decides it.
