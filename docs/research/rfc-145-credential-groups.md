# A run-all operation whose members have different credentials

Research for [RFC 145](../rfc/0145-one-environment-per-operation.md), after
the answers of the owner of 2026-12-20 on the note [the token reach and the
approval of a multi-workspace
operation](rfc-145-multi-workspace-token-and-approval.md) (round 1). This
note gives facts, options and one recommendation. It decides nothing. The
owner decides.

Date: 2026-12-20.

## The question

Round 1 recommended that each member of a run-all operation has the same
pool, the same identity and the same credential references (option 2B,
point 4). The owner did not accept that point: "the typical use case for
something like Terragrunt would be ... provisioning the same shape of
infrastructure ... for different environments or regions or accounts ... So
naturally, they would have different credentials."

The owner accepted the other parts: the member set of option 2B, and option
3B (one plan for each member, one signed digest over the commit, the context
and each plan binding, enforced for each workspace at the backend).

So the question is: how can one run-all operation cover members with
different credentials, and keep one trust domain for each credential set
(ADR 416 decision 2)?

## Method

- Each fact about OpenDustpan names its ADR or its file on main at
  `a913921`.
- Each fact about another project has the mark "fetched: URL". The pages
  were read on 2026-12-20. Only pages of the project or of its vendor were
  read. Some quotes came through a tool that summarizes, so an ADR must
  compare a quote with the page before it uses the quote. "Unverified"
  marks a fact that no primary source showed on that day.
- Product names are the names of other projects. OpenDustpan is not
  affiliated with any of them.

## Summary

- **Recommended: option D, one environment for each credential group.** The
  server puts the members of the 2B member set into groups by their stored
  pool, identity and credential references. Each group is one native
  `terragrunt run --all` in its own disposable environment. A team with one
  credential set has one group, and nothing changes for it.
- **The token rule of 2B applies to each group.** The token of a group
  writes only the members of that group. A member of another group is a
  source of outputs only, through the output read path that main has.
- **Option 3B stays: one digest over all groups, one signature of each
  approver.** The approval record is on the operation and cascades to the
  run of each workspace, as the owner answered. The server makes one decision for each group when it
  dispatches the apply of that group, and records it. A person signs again
  only when a group must plan again after another group applied.
- **The user states the order between groups. The server does not infer
  it.** The server can show one fact from its own records: a group read the
  outputs of a member that this operation changes. The note recommends that
  such a group plans again after its source applies.
- **Precedent agrees.** Each surveyed platform separates credentials by
  unit of execution: a stack, an environment or a deployment. Each one
  takes the order between those units from the user. Each tool that runs
  all units in one process gives that process one base identity that
  reaches every account.
- **One point needs an experiment before an ADR:** how a group environment
  gives Terragrunt the credential of each member with the token subject
  that main issues for one unit.

## Part 1. What we built, and its direction

Three stored settings make the authority of an environment (ADR 417
decision 4). They come only from the trusted source, in every mode.

- **The pool.** A runner pool sets the limits and the network of its jobs
  (ADR 130).
- **The identity.** On Kubernetes it is the service account of the pod. The
  unit names it, and the coordinator accepts it only from its allowlist
  (`runner.ServiceAccountFor`, `pkg/runner/coordinator.go`). The ambient
  cloud identity of that service account reaches each step of the pod, also
  a `hook` step (the change `operation-job`, open point 6).
- **The credential references.** They are the profile attachments of the
  namespace, the collection and the unit. The server resolves them to fixed
  revisions at the start of the job (ADR 203 decision 5).

More facts on credentials:

- A credential of a profile goes only to a step of the role `tool`. It
  lives on a volume in memory and only until that step ends (ADR 134
  decision 7, ADR 416 decision 3).
- The cloud login of a profile uses a token of the namespace issuer. Its
  default subject names the collection, the tool, the unit with its stable
  ID and the access. The plan phase has `access:read` and the apply phase
  has `access:write` (ADR 205 decisions 3 and 6, ADR 203 decision 6). So a
  cloud trust policy on main matches one unit and one kind of phase. The
  subject is a one-way door.
- All user code of one environment is one trust domain. "Assess their
  combined access" (ADR 416 decision 2).
- "A change of authority requires a new decision and a fresh environment"
  (ADR 416 decision 1).
- "Never combine grants. A team that needs distinct identities splits the
  work itself" (ADR 416 decision 4).
- The exit test of milestone 9 expects "one operation, one job, one
  disposable environment" and "no fan-out of jobs" (ADR 429 decision 2).

Facts on outputs between units:

- A job token reads the outputs of another unit only when a sharing rule of
  the producer names the unit of the job, and the starter holds
  `unit:read-outputs` on the producer (ADR 273 decision 5).
- The server gives a reader with only that action a reduced state document
  on the routes that OpenTofu uses for a state read (ADR 273 decision 7).
- The server records each such read as a dependency edge with the evidence
  `job` (ADR 153, `internal/dependency`).

Direction: the server issues a credential for one unit and one phase, from
stored settings. Authority never changes inside an environment. The server
does not parse `terragrunt.hcl` (ADR 416, the last consequence). Reads of
outputs across units have their own path and their own record.

## Part 2. Precedent

### Terragrunt

- A unit can name a role in `iam_role`. The flag `--iam-assume-role` and its
  environment variable take priority over the attribute of each unit
  (fetched: https://docs.terragrunt.com/reference/hcl/attributes/iam_role/).
  So the flag gives one role to all units of a run.
- "The --auth-provider-cmd flag tells Terragrunt to run a command for each
  unit and use the credentials it returns." One listed use is "a setup
  where units in different accounts depend on each other, and you want to
  assume a different role for each account". The command runs "in the
  context of the Terragrunt working directory". It answers JSON with
  `awsCredentials`, `awsRole` or `envs`. Terragrunt starts it with no shell
  (fetched: https://docs.terragrunt.com/features/units/authentication/).
  The documentation gives no exact count of calls for each unit.
- The documentation does not say that a unit cannot see the base credential
  of the caller, or the credential of another unit. All units run in one
  process tree. The source code was not read.
- `--filter` can repeat, and the results merge. `--queue-include-dir` is an
  alias for a filter on a directory. `--queue-strict-include` and
  `--queue-exclude-external` are deprecated, because strict inclusion and
  the exclusion of external dependencies are now the default (fetched:
  https://docs.terragrunt.com/reference/cli/commands/run/ and
  https://docs.terragrunt.com/migrate/queue-to-filter/). A note on the same
  page still says that Terragrunt asks about external dependencies. The
  pages give no version for these changes.
- For a dependency outside the queue, Terragrunt reads only its outputs. On
  the S3, GCS and Azure Storage backends it reads the state object. On each
  other backend it initializes the dependency and runs `tofu output`
  (fetched: https://docs.terragrunt.com/reference/hcl/blocks/dependency/).
- A dependency with no state fails the read. `mock_outputs` lets a plan
  continue (same page).
- With `--all`, Terragrunt adds `-auto-approve` to an apply. `--out-dir`
  stores one plan file for each unit (fetched:
  https://docs.terragrunt.com/features/stacks/run-queue/).

### Spacelift

- A cloud integration or an OIDC token belongs to one stack and one run.
  The OIDC subject holds the stack and `scope:<read|write>` (fetched:
  https://docs.spacelift.io/integrations/cloud-providers/oidc/).
- A stack dependency is declared by the user. A dependent stack takes
  outputs of its source as named inputs, through the Spacelift server. The
  outputs must come from a tracked run that applied. A failed run cancels
  the later runs of the chain. Each stack keeps its own plan policies and
  approval policies (fetched:
  https://docs.spacelift.io/concepts/stack/stack-dependencies).
- Terragrunt run-all is a property of one stack. The page says nothing on
  credentials, so the run has the one set of that stack (an inference).
  The limits page says that states "belong to their stack", and that a
  stack cannot read the state of a different stack (fetched:
  https://docs.spacelift.io/vendors/terragrunt/limitations).

### env0

- Cloud credentials belong to a project. An environment can replace them
  with its own variables (fetched:
  https://docs.envzero.com/guides/getting-started/connect-your-cloud-account).
- A workflow file lists environments, and `needs` gives the order. Each
  environment can set `requiresApproval` (fetched:
  https://docs.envzero.com/guides/admin-guide/workflows/workflow-file-reference).
- Outputs of an environment are stored in env0 and go to another
  environment as inputs. A project admin opts in (fetched:
  https://docs.envzero.com/guides/admin-guide/variables/environment-outputs).
- A Terragrunt run-all is one environment and one deployment (fetched:
  https://docs.envzero.com/guides/admin-guide/templates/terragrunt).

### Atlantis

- For more than one AWS account, the credentials file of the server needs
  "a default profile that is able to assume all required roles" (fetched:
  https://www.runatlantis.io/docs/provider-credentials).
- The security page warns that code in a plan can read the credentials of
  the server (fetched: https://www.runatlantis.io/docs/security).
- `execution_order_group` and `depends_on` give the order between projects.
  The user writes them (fetched:
  https://www.runatlantis.io/docs/repo-level-atlantis-yaml).

### Pulumi Deployments

- Deployment settings and the OIDC login belong to one stack. The subject
  holds the stack and the operation (fetched:
  https://www.pulumi.com/docs/deployments/deployments/oidc/aws/).
- No run covers more than one stack. A webhook on `update_succeeded` of one
  stack starts the deployment of the next stack, "with its existing
  deployment settings" (fetched:
  https://www.pulumi.com/docs/deployments/guides/dependent-stack-updates/).
- A stack reference reads outputs through the backend (fetched:
  https://www.pulumi.com/docs/iac/concepts/stacks/).

### Terramate

- `before` and `after` in a stack give the order. The user writes them
  (fetched: https://terramate.io/docs/cli/orchestration/order-of-execution).
- Credentials are environment variables of the host, or of a stack block.
  All stacks run as child commands of one process (fetched:
  https://terramate.io/docs/cli/orchestration/runtime-configuration).

### What the precedent shows

1. Where credentials differ, the platforms use one unit of execution for
   each credential set, and each has its own run and its own approval.
2. The user declares the order between those units. No surveyed platform
   infers it from code of the repository. Terragrunt infers order only
   inside its own process.
3. Outputs cross the boundary through the platform, as outputs only. The
   reader needs no cloud credential of the source.
4. A tool that runs all units in one process holds one base identity that
   reaches every account. Atlantis says so in plain words.
5. No primary source claims a separation between the units of one run-all
   process.

## Part 3. The options

The 2B member set is the same in each option: the units whose stored code
location is the repository and whose stored directory is the directory of
the operation or below it, at most 100, in one namespace.

### Option A. Groups, and the server infers the order

The server groups the members by pool, identity and credential references.
It runs one environment for each group, in dependency order, and passes
outputs between groups.

- The order needs a graph. The server holds no trusted graph before the
  run. It must parse the repository, which ADR 416 forbids, or run a
  discovery job, which the owner withdrew (ADR 416 decision 4).
- The stored dependency edges (ADR 153) are records of earlier reads. They
  are empty for a first run.
- Token rule of 2B: for each group. Approval of 3B: as in option D.
- Exit test: as in option D, plus a test of the order that the server
  made.

### Option B. One environment for each member

- This is the fan-out. Terragrunt no longer selects, orders or handles a
  failure, so it conflicts with ADR 416 decision 4. It also needs the full
  graph of option A.
- Token rule of 2B: not necessary. Each job keeps one unit (ADR 100
  decision 20).
- Approval of 3B: the digest can stay. The apply is one job for each
  member.
- Exit test: fails ADR 429 decision 2 as written ("no fan-out of jobs").
  Up to 100 pods for one operation.
- Security effect: the strongest separation. The subject of main matches
  with no change.

### Option C. One environment that holds all credentials

- Terragrunt runs once. Each credential set is in reach of the workload, at
  the same time or through a command for each unit.
- Token rule of 2B: as written, without point 4.
- Approval of 3B: as written.
- Exit test: no change to its form. A step on the separation of credentials
  cannot pass.
- Risk: the trust domain is the sum of all accounts. A hook, a module or a
  provider that only a staging member uses can call the production account
  with write access. Teams usually give a new module version to staging
  first, so untested code is the common case there. This is the default of
  Terragrunt and of Atlantis, and Atlantis warns about it. ADR 416 decision
  2 asks to assess the combined access, and decision 4 says "never combine
  grants". A pod has one service account, so members with different
  identities or pools cannot use this option at all.

### Option D. One environment for each credential group, native Terragrunt in each

This is the candidate of the lead, with the answers to its open points.

1. **Groups from stored settings only.** The group key is the pool, the
   identity and the list of resolved profile revisions of a member. The
   server reads stored settings. It parses no file of the repository.
2. **One group is the default case.** A team whose members have one key has
   one group, one job and one environment. This is step 4 of the exit test
   as ADR 429 has it.
3. **Native Terragrunt in each group.** The server gives each environment
   the stored directories of its members. The helper passes them as
   filters. Terragrunt selects, orders and handles failures inside the
   group. No shim and no discovery job exist.
4. **The token of a group.** It is the token of the starter, limited to the
   members of the group for state writes, locks and full state reads. Each
   other rule of 2B stays: the check of the starter on each member, no
   combined grants, the three agent layers, the limits.
5. **A dependency on a member of another group reads outputs only.** It
   uses the output read path of ADR 273 decision 5, under the sharing rule
   of the producer. A group never writes a workspace of another group. A
   member with no rule for its reader fails the read, and the error names
   the rule that is missing.
6. **The user states the order.** The default has no order: the groups run
   at the same time. A stated order is a stored setting or a field of the
   start request, never a file of the revision under review (the reason of
   ADR 417 decision 4). With an order, a failed group stops each later
   group, and the server records those groups as not started.
7. **Blast radius.** The start response and the page of the operation show
   each group before any code runs: its members, its pool, its identity,
   its profiles and its place in the order.
8. **Limits.** The operation keeps the limits of 100 members and one
   namespace. A limit on the number of groups needs a default value from
   the owner, and the API shows the effective value.

Security effect: each environment holds one credential set, and code of one
group never runs with the credential of another group. The grouping and the
order come from trusted input before dispatch.

Residual risk: inside a group, all members are one trust domain, as in round
1. The key compares what the server stores. Two profiles that give the same
cloud role make two groups, which costs an environment and is not a risk.

Cost: an operation can have more than one job. This changes the words of ADR
429 decision 2 for an operation with more than one group. It is a fan-out by
authority, not by unit, and the owner must accept it as such.

## Part 4. The answers to the points of the lead

### Point 1. Limit Terragrunt to a set of directories

Yes, by the documentation. Repeated `--filter` flags, or
`--queue-include-dir`, select directories that are not one subtree. External
dependencies stay out of the queue by default, and Terragrunt reads only
their outputs. The pages give no version for these defaults, and one note
on the run page still describes a prompt. The image pins a Terragrunt
version, so the e2e suite must show the behavior on that version before an
ADR names a flag.

### Point 2. Group B depends on a member of group A that changes

At the start, the server cannot know the dependency without the repository
code. It can know it after the plan phase, from its own records: the token
of group B read the outputs of a member of group A, and the plan of that
member has a change.

- Refuse the start: not possible, because the fact is not available then.
- Plan B against the current outputs and state the risk: the plan of B is
  exact and can be wrong. This is residual risk 2 of round 1.
- Require an order, and plan B again after A applies: recommended.

Recommended rule: when the records show such a read, the set revision
shows a finding on group B that names the member of group A. Group B does
not apply in that revision. After group A applies, group B plans again in a
new revision, in a fresh environment. With no stated order, the operation
ends after the groups that can apply, and the error names the setting. A
scope with no approval rule has no wait in the new revision.

Limit: a dependency that uses mock outputs and reads nothing leaves no
record. The server cannot see it. Round 1 says the same for one
environment.

### Point 3. The exit test of milestone 9

ADR 429 replaced the exit test of ADR 304 on 2026-12-19. Its steps 4 and 5
wait for this research, because step 4 says "1 operation in 1 environment".
The effects of option D on that test:

- Steps 1 to 4 stay. Step 4 has 3 units with one credential set, so it has
  one group, one job and one environment.
- Decision 2 of ADR 429 needs new words for more than one group: one
  environment for each credential group, no discovery job, and no change
  order that the server makes by itself.
- A new step can prove the separation: 3 units in 2 groups. Pass: 1
  operation and 2 jobs. The call record of the test provider shows no call
  of a member with the credential of the other group. A state write of
  group 1 with the token of group 2 has a refusal and a denied audit entry.
- Step 7 has one more fact for a stated order: a failed group leaves each
  later group not started, with a record.

Proposed words for steps 4 and 5, and for one new step, under option D.
The steps after it move down by one number.

> 4. **Run-all on a runner, one credential group.** `terragrunt run --all
>    apply` over 3 units with the same pool, identity and profiles runs as
>    1 operation. Pass: the suite finds 1 credential group, 1 job for each
>    phase and 1 environment for each phase, no discovery job and no change
>    order that the server made by itself. Each of the 3 workspaces has 1
>    new state version and 1 history entry. The token reaches only the
>    member set that the server stored before dispatch. A request for a
>    workspace outside the set has a refusal and a denied audit entry.
> 5. **Run-all on a runner, two credential groups.** The same command over
>    3 units, where 1 unit has other profiles than the other 2, runs as 1
>    operation. Pass: the start response lists 2 groups with their members
>    before any code runs. The suite finds 1 environment for each group and
>    each phase, and no discovery job. The call record of the test provider
>    has no call for a member with the credential of the other group. A
>    state write or a lock of a member of group 1 with the token of group 2
>    has a refusal and a denied audit entry. A read of the outputs of a
>    member of group 1 with the token of group 2 passes only under a
>    sharing rule of that member.
> 6. **The review holds.** Pass: the operation holds one approval record
>    with one digest over the commit and the plan of each member. The run
>    of each workspace shows that approval and links to it. No workspace
>    applies before its own plan passes the gates of its own workspace (ADR
>    224 and ADR 395 decision 1). The apply of each workspace uses its
>    approved plan. The call record of the test provider has no apply call
>    before the approval. A new commit, or a new plan of one member, voids
>    the approval for each member. An access token that no requirement
>    names by stable ID cannot approve.

The step "a failure in one unit" needs one more fact for a stated order: a
failed group leaves each later group not started, with a record.

Only the owner can change ADR 429. This note changes no ADR.

### Point 4. Precedent for a rollout over accounts

Part 2 has the sources. Spacelift stack dependencies and env0 workflows are
the closest match to option D: one run for each credential set, an order
that the user declares, outputs through the platform, and an approval at
each unit of execution.

## Part 5. Option 3B with groups

On 2026-12-20 the owner also answered point 4 of round 1. The object of
the approval is a record on the multi-workspace operation. It cascades to
the run of each workspace: each run shows the approval and links to it.
"It should work the same as any other run?" So the approval rules of each
workspace decide who can approve for that workspace, and a bot approves
only when the requirement names it by stable ID (ADR 431 decision 2). This
replaces the sentence of round 1 that no bot signs until RFC 134 has its
answer.

The lead asks: one signature over all groups, or one for each group?

ADR 416 decision 1 asks for "a new decision and a fresh environment" at a
change of authority. The note reads "decision" as a decision of the server
that has a record. It does not always need a new signature of a person.
The owner can read it differently, so it is a point for the owner.

Recommended:

1. **One set revision, one digest.** The revision holds the commit and, for
   each group, its context digest (ADR 418 decision 3 already covers the
   pool and the identity), its members and the plan binding of each member.
   It also holds the stated order. The approver sees the full blast radius
   on one page and signs one digest.
2. **Requirements stay with each member, and the approval cascades.** The
   approval record is on the operation. A signature fills a slot for each
   member whose requirement lists the approver, as in 3B point 3. The
   server writes the result on the run of each member, with a link to the
   record of the operation. A member whose own rules the signatures do not
   meet stays not approved, also when each other member is approved.
3. **One recorded decision for each group.** In the transaction that
   dispatches the apply of a group, the server checks again each member of
   that group: the signatures are on the current revision, the gates of the
   member passed, and its plan binding holds (`job.CheckPlan`). It writes
   one record for the group. A group whose check fails does not start, with
   a denied audit entry.
4. **A fresh environment for each group and each phase.** The apply of a
   group never uses the environment of its plan or of another group.
5. **A person signs again only for a new revision.** That occurs after a
   new commit, a new plan, a partial failure, or the rule of point 2.

The candidate asks for an approval for each group, with one step in the
console for several groups. The security effect is the same as one digest
with one record for each group, because the gates of each workspace decide
in both. One digest matches what the owner accepted, and the approver cannot
sign a part without the view of the whole. The cost of the recommendation:
a group cannot apply before the requirements of its own members are
complete, and the server needs the record of point 3.

## Part 6. Recommendation

Option D, with the group as the unit of the token (Part 3), the rule for a
dependency between groups (Part 4, point 2) and one digest with one recorded
decision for each group (Part 5).

It keeps what the owner accepted in round 1, and it follows the withdrawal
reasons of ADR 416: the server reads no repository code, no pod exists for
each unit, and each environment has one credential set. It matches the
precedent of the platforms.

## Part 7. Points for the owner

1. Option D: one environment for each credential group, with the group key
   of pool, identity and resolved profile revisions?
2. Does an operation with more than one group fit the goal "one environment
   per operation"? It needs new words in ADR 429 decision 2.
3. The order between groups: stated by the user, in a stored setting or in
   the start request, with no order as the default?
4. A group that read outputs which the operation changes: plan again in a
   new revision after the source applies?
5. One signed digest over all groups with one recorded decision for each
   group, or one signature for each group? The answer of the owner on
   point 4 of round 1 (one record on the operation that cascades to each
   run) fits the first form.
6. A default limit on the number of groups of one operation.
7. The words of steps 4, 5 and 6 of the exit test in Part 4, point 3.

## Part 8. The whole answer, for one ADR

This list joins both notes. "Accepted" marks an answer of the owner of
2026-12-20. "Recommended" marks a point that waits for the owner.

1. **Member set (accepted).** The server stores the member set before
   dispatch. The default set holds the units of the namespace whose stored
   code location is the repository of the operation and whose stored
   directory is the directory of the operation or below it. An explicit
   list of stable unit IDs can only make it narrower. The limits are 100
   members and one namespace.
2. **Starter (accepted with 2B).** The server checks the starter on each
   member, alone, at the start and on each request. It combines no grants.
   A member that the starter cannot run refuses the start by name. The
   three layers that refuse an agent principal stay.
3. **Credential groups (recommended).** The server groups the members by
   stored pool, identity and resolved profile revisions. Each group has its
   own disposable environment for each phase, with native Terragrunt
   limited to the directories of its members.
4. **Token (recommended).** The token of a group is the token of the
   starter, limited to the members of the group for state writes, locks and
   full state reads. A read of the outputs of another unit uses the sharing
   rule of that unit. A request outside this reach fails closed with a
   denied audit entry.
5. **Order (recommended).** No order is the default. The user can state an
   order between groups in trusted input. A failed group stops each later
   group. A group that read outputs which the operation changes plans again
   in a new revision after its source applies.
6. **Plans and digest (accepted as 3B).** The plan phase stores one plan
   for each member with its binding. One set revision holds the commit, the
   context of each group, the members and each binding. A new commit, a new
   plan or a change of context voids the signatures.
7. **Approval record (accepted).** The record is on the operation and
   cascades to the run of each workspace. The rules of each workspace
   decide who approves for it. A bot approves only when the requirement
   names it by stable ID.
8. **Dispatch of an apply (recommended).** The server makes and records one
   decision for each group, in the dispatch transaction. The apply runs in
   a fresh environment.
9. **Enforcement (accepted as 3B).** The backend lets a member write state
   only when it is in the signed revision, its own gates passed and its
   state version is the version that its plan read. The approval floor is
   the second layer.
10. **Partial failure (accepted as 3B).** Terragrunt owns the order and the
    failures inside a group. The server records each member as applied,
    failed or not started. The operation ends `partially-applied`, and a
    retry is a new revision.
11. **Blast radius (recommended).** The start response and the page of the
    operation show the groups, their members, their authority and the order
    before any code runs.
12. **Residual risks to state in the guide.** All members of one group are
    one trust domain. The server cannot prove that the tool applied the
    stored plan to the cloud API. A plan with mock outputs is exact and can
    be wrong.

## Limits of this note

- No code was written and no experiment ran.
- **The credential of each member inside a group needs an experiment.** The
  issuer subject of main names one unit (ADR 205 decision 6). A group
  environment runs one Terragrunt for many units. Two ways exist. The
  server can open the profiles one time for the group, with no unit in the
  subject, and then a trust policy on a unit fails closed. Or Terragrunt can
  call the helper for each unit through `--auth-provider-cmd`, and the
  server opens the profiles for that member. The second way keeps the
  subject, and it does not separate the members of a group. The delivery
  protocol across the container boundary is also an open question of the
  change `operation-job`.
- The read of outputs by Terragrunt through the TFE-compatible routes, with
  a token that has only the output read, was not run. The e2e suite must
  show it.
- Terragrunt flag behavior comes from documentation that names no version.
- Digger was not read.
