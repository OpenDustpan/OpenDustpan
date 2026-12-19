# Research: the token reach and the approval of a multi-workspace operation

Question ([RFC 145](../rfc/0145-one-environment-per-operation.md), open owner
questions 2 and 3): one operation on an OpenDustpan runner touches more than
one OpenTofu workspace or Pulumi stack, for example `terragrunt run --all`.

- Question 2: which units does the token of that operation reach, and how
  does the server fix that set before dispatch?
- Question 3: what does a person approve, and how does the apply of each
  unit bind to its approved plan?

Date: 2026-12-19

This note gives facts, options and one recommendation for each question. It
decides nothing. The owner decides in RFC 145 (ADR 15). The sections "What we
built" and "Precedent" report facts. The sections "Options" and
"Recommendation" are analysis.

Method:

- Each fact about OpenDustpan names its ADR or its file on main at
  `4052d03`.
- Each fact about another project has the mark "fetched: URL". The pages
  were read on 2026-12-19 through a tool that summarizes. So a quote is
  short, and an ADR must check it against the page before it quotes it.
  "Unverified" marks a fact that no primary source showed on that day.
- Product names are the names of other projects. OpenDustpan is not
  affiliated with any of them.

Inputs from the owner that this note does not question:

- RFC 145 question 1 has the answer B: the goal "run-all on OpenDustpan
  runners" stays, with one environment for each operation (ADR 416). The
  drafts of the fan-out plan are withdrawn.
- Advanced controls are opt-in. A small team configures nothing. An
  enterprise team opts in.
- No side effect without notice: a change that crosses units shows its
  blast radius to the person who makes it.
- A bot approves only when a requirement names the bot by its stable ID. An
  approval binds to the exact commit and plan.

## Summary

- **Question 2, recommended: a member set that the server stores before
  dispatch.** The server computes the set from data that it already holds
  under unit administration: the code location and the directory of each
  unit. The token is the token of the starter, limited to that set. The
  server checks the starter on each member, alone. It combines no grants.
  A request for a unit outside the set fails closed with a denied audit
  entry.
- **Question 3, recommended: one approval of one set revision, enforced for
  each workspace at the backend.** The plan phase stores one plan for each
  member, with the binding that a job has today. A set digest covers the
  commit, the context and each plan. A person signs that digest. The
  backend lets a member write state only when the member is in the signed
  revision, its own gates passed, and its state version is the version
  that its plan read.
- **Precedent agrees on two points and warns on one.** Platforms that issue
  a credential for each unit take the reach from settings outside the
  repository. Tools that run all units in one process hold one ambient
  credential, and their documentation warns about it. No surveyed tool
  binds one approval to the plans of a multi-unit run. Two of them say so
  in their documentation.
- **One limit stays in each option.** All user code of one environment is
  one trust domain (ADR 416 decision 2). The server controls the state
  backend. It does not control what the tool sends to a cloud API. The
  workload identity of the environment decides that reach.

## Part 1. What we built, and its direction

### The token

- A job token is an access token of the principal that started the job,
  limited to the unit of the job, with the expiry of the claim. It adds no
  action (ADR 100 decision 20).
- `identity.JobTokenRule` refuses each action of a job token on an object
  that is not the unit of its job. It compares the stable unit ID, never the
  name. It reads the unit of the job on each request, and a failed read
  refuses the token (`pkg/identity/jobtoken_rule.go`).
- Two reads pass the rule for another unit: the outputs and the secret
  outputs of a unit. The sharing rules of that unit and the grants of the
  starter decide them (same file, and `pkg/outputshare`).
- At `state.write`, `jobTokenWrite` refuses a write to a unit that the job
  does not hold. A phase that did not pass `change.apply` writes only the
  lock of its plan (`pkg/gate/service.go`). A `deny` gate also stops a job
  token (ADR 395 decision 1).
- The job claim of the gate already holds a list: `JobClaim.Units` is
  `[]identity.Object` (`pkg/gate/service.go`). The rule of job tokens reads
  one unit (`JobUnits.UnitOfJob`).
- ADR 401 decision 3 (owner, in force) gave the precedent for a token wider
  than one unit: no stored grant, the token of the starter, a narrower
  limit, a check of the starter on each unit, and three layers that refuse
  an agent. Option K1 of RFC 115, a grant on the namespace, was refused
  because it "makes the token wider than its principal".
- ADR 416 decision 5 lists what the security review asks of the later
  decision: fix the set from trusted input before dispatch, limit the token
  to that set, keep the three agent layers, and keep the count limit (100)
  and the namespace limit of ADR 401 decision 6.
- Each unit stores a code location with a repository, a ref and a directory
  (`pkg/unitsettings`, the field `codeLocation.directory`). The settings are
  under unit administration and each change has an audit entry.

Direction: the token is always the starter, made narrower. The limit is a
stored fact that the server reads on each request. Reads of outputs across
units already have their own path. The data structures already allow a list
of units in one place.

### The plan, the approval and the apply

- An approval of a job binds to a stored plan: the plan ID, the hashes of
  its two parts and the state version that it read (`job.PlanBinding`, ADR
  102 decision 7). The dispatch of the apply checks the binding in its
  transaction (`job.CheckPlan`). A stale plan sends the job back to plan.
- A change order is the native object for many units under one review. A
  revision holds 1 to 100 units of one namespace. Its digest
  (`cho-digest/1`) covers each unit and the binding of its plan. A
  signature holds the digest that the approver saw. A new revision voids
  the signatures (ADR 190 decision 3, ADR 191 decisions 4 to 7).
- The binding level is a visible setting: L0 the commit, L1 the set of
  operations (the default), L2 the exact plan. Pulumi has L2 only when the
  Pulumi CLI marks update plans stable, and the server never falls back
  (ADR 299 decision 9). The approval floor stops a new delete or replace at
  each level (ADR 299 decision 10).
- The approval of a preview binds the source head and a digest of the
  operation and its context: target, directory, commands, image digest,
  pool and identity (ADR 418 decision 3). A new head voids it.
- An uploaded plan binds in the same way, and its apply presents the hash
  when it opens its apply claim (ADR 378 decisions 1 and 3).
- The gates of each workspace decide for that workspace: the backend
  refuses a state write or a lock for a workspace whose own gates did not
  pass (ADR 224, ADR 395, ADR 416 decision 5).
- A machine can approve a job only under four conditions: named by stable
  ID, never the starter, no fresh window, and marked (owner decision 7 of
  2026-11-20, RFC 134, the change `machine-approvals`, parked). Change
  orders keep "an approver is a person in a session" (ADR 225 decision 7).
- A fresh step is opt-in (ADR 385).
- A change of authority needs a fresh environment. A live checkout never
  passes an approval that grants more access (ADR 416 decision 1, RFC 145).

Direction: an approval binds to a digest of exact things, the server checks
again at dispatch, and each workspace keeps its own gates. The check is at
the edge that the server owns: the claim and the state backend.

## Part 2. Precedent

### Terragrunt

- `run --all` runs the command on each unit that it discovers from the
  files of the directory, with filters from the command line. fetched:
  https://docs.terragrunt.com/reference/cli/commands/run/
- Terragrunt makes no credential. The process uses the credentials of its
  environment. (Analysis of the same page.)
- A plan fails for a unit whose dependencies "have never been deployed".
  Mock outputs avoid the failure. The page warns of "unexpected results
  when applying saved plans". fetched:
  https://docs.terragrunt.com/features/stacks/run-queue/
- `--out-dir` stores a plan file for each unit, and the apply uses it: "the
  generated plan will be used when performing the apply." "If a plan is
  missing for any unit, the command will fail." (same pages)
- `--out-dir` does not fix the set of units. The documentation says that it
  does not restrict which units the apply discovers, and that the apply
  needs the same filter as the plan. (same pages)
- The apply of `run --all` adds `-auto-approve`, because the units share
  one standard input. `--no-auto-approve` turns that off. (run page)
- `--queue-ignore-errors` continues after a failed dependency and "can lead
  to inconsistent state". Dependencies outside the directory are not in the
  run by default. (run page) The exact words for the default skip of
  dependents: unverified.
- A Terragrunt 1.2.4 `run --all` applied two units in one disposable
  environment in the experiment of RFC 145.

### Spacelift

- A credential belongs to one stack and one run. The OIDC subject holds the
  stack ID, the run type and `scope:<read|write>`. A proposed run gets the
  read scope. fetched:
  https://docs.spacelift.io/integrations/cloud-providers/oidc
- Stack dependencies make one run for each stack. On a failure "all
  subsequent runs will be cancelled", and stacks at the same level are not
  affected. fetched:
  https://docs.spacelift.io/concepts/stack/stack-dependencies
- The approval is for the run of one stack. fetched:
  https://docs.spacelift.io/concepts/run/tracked
- Run-all inside one stack is a mode with stated limits: "Spacelift does
  not use the plan files in the apply phase.", "there is a possibility of
  changes happening between the planning and applying phase.", and mock
  values can reach plan policies. fetched:
  https://docs.spacelift.io/vendors/terragrunt/limitations

### env0

- One environment can run all modules. The apply uses the plan files and
  "expects all modules to have plan files". A plan with dependencies that
  are not applied gives only some of the files. fetched:
  https://docs.envzero.com/docs/terragrunt
- The way out is a variable that skips the plan. The page calls it "risky",
  and it needs automatic approval. (same page)
- Workflows group environments with dependencies. fetched:
  https://docs.envzero.com/docs/workflows. An approval for each
  sub-environment and the credentials of each: unverified.

### Atlantis

- One stored plan file for each project. The apply uses that file. An apply
  with no arguments applies "all unapplied plans from this pull request".
  fetched: https://www.runatlantis.io/docs/using-atlantis
- The requirements `approved`, `mergeable` and `undiverged` come from the
  configuration of the server. A file of the repository changes them only
  when the server allows the override. fetched:
  https://www.runatlantis.io/docs/command-requirements
- The approval does not bind to the plan: "It does not check whether the
  approval was given before or after the latest plan or push." (same page)
- A plan locks the directory and the workspace until the merge or the
  close. fetched: https://www.runatlantis.io/docs/locking
- `execution_order_group` and `depends_on` order the projects: "Can't apply
  your project unless you apply its dependencies." fetched:
  https://www.runatlantis.io/docs/repo-level-atlantis-yaml
- The credentials are those of the server, for all projects. The security
  page says that code at plan time "could then exfiltrate your
  credentials". fetched: https://www.runatlantis.io/docs/provider-credentials
  and https://www.runatlantis.io/docs/security

### Pulumi Deployments

- Deployment settings are "defined on a per-stack basis". fetched:
  https://www.pulumi.com/docs/deployments/deployments/using/settings/
- Each deployment gets a new OIDC token. The subject holds the
  organization, the project, the stack, the operation and `scope:write`.
  fetched: https://www.pulumi.com/docs/deployments/deployments/oidc/
- A deployment of one stack can start a deployment of another stack through
  a webhook. The page gives no order across several stacks. fetched:
  https://www.pulumi.com/docs/deployments/deployments/using/triggers/
- Update plans are "currently experimental and subject to change". An
  update with a plan fails at once when it differs from the plan. fetched:
  https://www.pulumi.com/docs/iac/concepts/update-plans/
- An approval gate for a deployment: unverified.

### OpenTofu

- A saved plan holds the full configuration and the planned values. The
  documentation says to treat it as sensitive, or to use plan encryption.
  fetched: https://opentofu.org/docs/cli/commands/plan/
- The apply of a saved plan asks for no confirmation and takes no other
  planning option. fetched: https://opentofu.org/docs/cli/commands/apply/
- The apply refuses a saved plan when the serial or the lineage of the
  state changed after the plan ("Saved plan is stale"). This is in the
  source, not in the documentation. fetched:
  https://github.com/opentofu/opentofu/blob/main/internal/backend/local/backend_local.go
- A read of the state of another workspace through the remote state data
  source needs "access to the entire state snapshot". The documentation
  recommends published outputs in place of it. fetched:
  https://opentofu.org/docs/language/state/remote-state-data/

### Tokens of CI systems

- The GitHub Actions job token is for one repository and ends with the job.
  The workflow file can make it narrower. fetched:
  https://docs.github.com/en/actions/concepts/security/github_token
- An environment with required reviewers holds its secrets until a reviewer
  approves the job. fetched:
  https://docs.github.com/en/actions/reference/workflows-and-actions/deployments-and-environments
- The GitLab job token is valid only while the job runs. Its allowlist of
  projects holds only the own project by default, and a maintainer changes
  it in the settings, not in the pipeline file. fetched:
  https://docs.gitlab.com/ci/jobs/ci_job_token/
- AWS session policies "limit permissions for a created session, but do not
  grant permissions". fetched:
  https://docs.aws.amazon.com/IAM/latest/UserGuide/access_policies.html

### What the precedent shows

1. A platform that controls the credential issues it for one unit and one
   run, with read or write in the claims.
2. The reach comes from settings outside the repository. Code of the
   repository can make it narrower, not wider.
3. A tool that runs many units in one process holds one ambient credential.
   The set of units comes from code of the repository.
4. The strong binding is a saved plan for each unit, which OpenTofu refuses
   after a state change.
5. No surveyed tool binds one approval to the plans of a multi-unit run.
   Mock outputs make some of those plans inexact.
6. A partial failure never rolls back. Dependents stop, units at the same
   level continue, and a retry is a new run.

## Part 3. Question 2: the token reach

Two reaches exist, and the options must keep them apart:

- **Write reach:** state writes, locks and full state reads of a member.
- **Read reach:** the outputs of a unit that a member depends on. The
  existing output read path covers this for a unit outside the set, under
  the sharing rules of that unit and the grants of the starter.

### Option 2A. No wider token

Keep ADR 416 decision 5 as the final rule. A multi-workspace operation on a
runner stays disabled. A team uses a change order, or runs Terragrunt
locally or in its own CI.

- Security effect: no new reach. No new code path for a token.
- Cost: it does not meet the goal that the owner kept in question 1.

### Option 2B. A member set that the server stores before dispatch

The start request names a directory, or a list of units by stable ID. The
server makes the member set before dispatch and stores it on the operation.

1. **The default set needs no configuration.** The members are the units of
   the namespace whose stored code location is the repository of the
   operation and whose stored directory is the directory of the operation
   or is below it. The server reads stored unit settings only. It parses no
   file of the repository (ADR 416, the last consequence).
2. **An explicit list is the other source.** The starter can send a list of
   stable unit IDs. The list can only make the default set narrower.
3. **The starter is checked on each member, alone.** The server checks the
   run action of the starter on each member at the start, and again on
   each request of the token. A member that the starter cannot run refuses
   the start, and the error names the unit. The server does not drop the
   member without notice, and it combines no grants.
4. **One environment, one authority.** Each member must resolve to the same
   pool, the same identity and the same credential references. A member
   that differs refuses the start, and the error names the unit and the
   setting. The team then splits the work (ADR 416 decision 4).
5. **The limits stay.** At most 100 members, all in one namespace (ADR 401
   decision 6). The effective limit shows in the API.
6. **The token.** It is the token of the starter, limited to the stored
   set. The phase decides the kind of reach: a plan phase reads state and
   writes only the lock of its plan, and an apply phase writes only the
   members that question 3 allows. A request for a unit outside the set
   fails closed, with a denied audit entry that names the operation.
7. **A unit that Terragrunt finds and the set does not hold.** The backend
   refuses it. The operation fails for that unit with an error that names
   the workspace and the command that shows the set. A `cloud` block of the
   repository never extends the set.
8. **The three agent layers stay** (ADR 401 decision 3), each with its own
   denied audit entry.
9. **Blast radius.** The start response and the job page show the set
   before any code runs: each member, its gates and its identity. A change
   to the code location of a unit shows which directories of run-all
   operations now reach that unit.

- Security effect: the reach is a stored fact from trusted data, fixed
  before user code runs. A branch cannot change it. The worst case of a
  hostile repository is the set that the starter saw and can already run.
- Residual risk: the workload identity reaches what the pool gives it,
  whatever the token allows. Point 4 keeps that equal to the reach of one
  member.
- Cost: `JobUnits` answers a set, and each layer of the token rule gets a
  hostile test for a unit outside the set.
- Opt-in controls for an enterprise team: a lower member limit for a scope,
  and a setting that requires the explicit list.

### Option 2C. The set comes from the run

The token is the token of the starter, limited to the namespace. The server
records the workspaces that the plan phase touches, and limits the apply
token to that record.

- Security effect: code of the repository decides the reach of the plan
  phase. A branch can read the full state of each workspace that the
  starter can read. The security review of RFC 145 asks for a set "from
  trusted input before dispatch", and this option does not give one.
- Cost: lowest for the user, because no unit needs a code location.

### Recommendation for question 2

Option 2B. It follows ADR 401 decision 3 (the starter, made narrower, with
a check on each unit) and it meets each request of the security review in
ADR 416 decision 5. A small team gets the default set from settings that it
has already. The explicit list and the lower limits are opt-in.

The decision would replace "one job, one unit" of ADR 100 decisions 2 and 20
for this one operation kind only. Each other job keeps one unit.

## Part 4. Question 3: the plan, the approval and the apply

### Option 3A. One approval of the commit and the context

A person approves the operation: the commit and the context digest of ADR
418 decision 3, with the member set. Terragrunt plans again inside the apply.

- Security effect: the approver does not see what applies. This is level L0
  for each member, also where the scope sets L1 or L2. It does not meet
  "approval binds to the exact commit and plan".
- Precedent: run-all in one Spacelift stack works in this way, and its
  documentation lists the gap.

### Option 3B. One approval of a set revision, enforced for each workspace

1. **The plan phase** runs the native command with a plan directory. The
   helper stores one plan for each member, with the binding of today: the
   plan ID, the two hashes and the state version that the plan read.
2. **The set revision** holds the commit, the context digest of ADR 418
   decision 3, the member set and the binding of each member. Its digest
   has a version name, as `cho-digest/1` has. A member with no stored plan
   makes no revision: the plan phase fails and names the member.
3. **Each workspace keeps its gates.** The server evaluates the gates of
   each member on the plan of that member. The requirements of the revision
   are the requirements of all members together. One signature can fill a
   slot for each member that lists the approver. The rule of distinct
   people stays.
4. **A person signs the digest that they saw.** The page shows each member,
   its operations and its requirements. A new commit, a new plan of any
   member or a change of the context voids the signatures.
5. **A bot** fills a slot only where the requirement of that member names
   it by stable ID, under the four conditions of RFC 134. Until the owner
   accepts RFC 134, no bot signs a set revision.
6. **The apply phase runs in a fresh environment**, because the authority
   changes (ADR 416 decision 1). The helper puts the stored plans in the
   plan directory, and the native command applies them.
7. **The backend enforces the binding for each member.** A state write or a
   lock of a member passes only when the member is in the signed revision,
   its own gates passed, and its current state version is the version that
   its plan read. Each refusal writes a denied audit entry. A refused member
   fails in Terragrunt, and Terragrunt does not start its dependents.
8. **The approval floor is the second layer.** The server compares the
   operations of each state write with the operations that the approver
   saw. A new delete or replace is a finding on the operation, and it stops
   each later write of that operation.
9. **Partial failure.** Terragrunt owns the order and the failure handling.
   The server records each member as applied, failed or not started, and
   the operation ends `partially-applied`. A retry is a new set revision
   with new signatures.
10. **Zero configuration.** A scope with no approval rule has no
    requirement. The operation plans and applies with no wait, and the
    record holds the digest.

- Security effect: the approval binds to the commit and to each plan. The
  server enforces it where it has control: the claim and the state backend.
- Residual risk 1: the workload is one trust domain. The server cannot
  prove that the tool applied the stored plan file to the cloud API. Points
  7 and 8 limit and record a difference. They do not prevent a cloud call.
  A single-unit job with a hook has the same limit today.
- Residual risk 2: a plan of a member whose dependency has a pending change
  can hold mock values. That plan is exact, and its content can be wrong.
  The approver sees those values. Precedent has no better answer: env0
  fails, and Spacelift plans again. An opt-in strict rule can refuse a
  revision where Terragrunt reports a member with mock values. The report
  comes from user code, so it is a correctness aid, not a security layer.
- Pulumi: L2 is not available until the Pulumi CLI marks update plans
  stable (ADR 299 decision 9). A set with a stack binds at the level of its
  scope, and the server does not fall back.

### Option 3C. An approval for each workspace inside the operation

The operation stops before each member and waits for the approvers of that
member.

- Security effect: the strongest match to the gates of each workspace.
- Cost: the environment must wait with a live checkout and live
  credentials through an approval. RFC 145 forbids that. With a fresh
  environment for each member, this is the fan-out that the owner withdrew.

### Recommendation for question 3

Option 3B. It reuses the binding of a job (ADR 102 decision 7), the digest
and signature form of a change order (ADR 191) and the context digest of a
preview (ADR 418 decision 3). The gates of each workspace do not change
(ADR 416 decision 5). The note recommends that the decision state both
residual risks in plain words in the guide.

## Part 5. Points for the owner

1. Question 2: option 2B, with the default set from the stored code
   location and directory of each unit?
2. Question 2: must each member have the same pool, identity and credential
   references, with a refusal that names the unit?
3. Question 3: option 3B, one signed set revision with enforcement for each
   workspace at the backend?
4. Question 3: is the object of the approval a new record on the operation,
   or a change order that the operation makes? The digest and the
   signatures are the same in both. A change order keeps "an approver is a
   person in a session" (ADR 225 decision 7), so it excludes a bot.
5. The exit test of ADR 304, step 3, expects a discovery job and three
   apply jobs. Under answer B it needs new words: one operation, three
   state versions, and no state write outside the member set.

## Limits of this note

- No code was written and no experiment ran. The Terragrunt behavior with a
  plan directory comes from its documentation and from the RFC 145
  experiment, which used local state.
- Quotes of other projects came through a tool that summarizes.
- Digger and Terramate were not read.
