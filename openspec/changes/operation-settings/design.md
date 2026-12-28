# Resolve execution settings

Use `unitsettings.Resolve` for defaults. Keep the effective values and
their origins in a private `resolvedSettings` value. Resolve settings
without opening credentials or running a login.

## Execution and failure handling

Apply unit and namespace defaults for each category without a selector.
An administrator sets the selector for execution settings. The selector for gate and
approval rules is a change of its own (see "Out of this change"). Keep selectors, the
pinned branch, the preview mode and platform limits outside the revision under review. Audit changes and show
the effective values and their origins in the API.

For each category, read only the selected source. Name a profile by its stable
ID. Each start pins the revision in its job. Read repository files through the forge connection.
The unit pins the settings branch (default, the protected branch).
Under the [21 December decision](proposal.md#what-changes), require protection
for pinned execution settings only if the unit enables "require a protected branch".
This setting defaults to off. Show its effective value and the protection
status of the pinned branch in the API. ADR 438 records the change to
ADR 417 decision 3. An apply uses the commit SHA of its plan.
Never take rules from a proposed revision or a commit that a request names.
Refuse a missing or unreadable selection without fallback.

A resolver that opens no credentials does not isolate a workload. Every
step, including a hook, can inherit the service account's cloud identity.
The workload can read a cloud token that the cluster adds (ADR 434).
The owner accepted this reach (ADR 438 decision 8). The guide says so. The
credentials that OpenDustpan delivers still go only to the tool step.

## Preview input

For repository execution settings, keep the proposed file separate from
the trusted settings. Show both effective values and the file diff for the
exact source head. The `operation-preview` change governs the
choice under ADR 418.

- **Trusted (default).** Use trusted execution settings.
- **Approval.** An eligible reviewer can choose trusted settings or approve
  the displayed proposed settings for this preview before execution.
- **Automatic.** Only explicit unit configuration permits proposed settings
  without extra approval for that choice. For a fork or an author without
  a stored grant on the unit, record the reason and use approval mode.
  Record the rule that permits automatic execution. Never sign for the
  author.

Every mode retains trusted rules, platform limits and credential restrictions.
A future sensitive-path rule can require separate approval in any mode.
A preview cannot authorize an apply. Bind approval to the exact head, choice and digest of the
effective operation and context. Resolve again and check current policy
before dispatch. A new head or a material change invalidates approval.

The decision input contains resolved tool, argument lists, paths, deadlines,
image digest, pool and identity references. The display also includes the
file path or profile ID and revision. Never interpret a proposed profile
reference as permission to read that profile.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the unit, the source, the revision and the reason.

1. **The fields of a proposed revision.** Decode a proposed file into the
   type `execution.Block`. It has only the image, the commands of the
   operation kinds and the timeouts. A preview uses the commands of its kind. Pool cancel grace in the
   [lifecycle draft](https://github.com/OpenDustpan/OpenDustpan/pull/5485)
   is outside those timeouts. It has no field for the pool, the
   identity, the network access or a credential reference, so a proposed
   file cannot carry them. The decode refuses an unknown field. So a file
   that sets the pool, the identity, the network access or a credential
   reference is refused. The resolver never replaces a refused field with
   the trusted value in silence: the whole file is refused.
2. **Document boundary.** Refuse a settings document larger than 64 KiB
   (65,536 bytes) before decoding. Stop the read at byte 65,537.
   The limit counts the execution block only. The write of a profile checks
   the block too, so a stored block never exceeds the limit.
   Check repository files at the boundary:
   - The decode is strict: one document, no unknown field, no duplicate key.
   - The path is a constant. No request, setting or file gives it. A tree
     entry that is a symbolic link or a submodule is refused before the read.
3. **A profile reference in a file.** The block has no field for a profile, so the decode
   refuses the file before any read. The resolver is the second layer: it takes the
   profile ID from the selector only, and never from a file.
4. **The trusted source.** The pool, the identity, the network access and
   the credential references come from the trusted source only. The resolver
   reads them from the trusted value, never from the candidate.
5. **Stored custom steps.** At operation start, but not for a drift check, refuse a unit that still
   stores custom steps and selects another execution settings source.
   Name the unit and give the single command to move the steps into its
   profile. Leave the steps in place and dispatch nothing. The command names
   its target profile. It gives a warning when the unit does not select that
   profile, because the steps then do not run.

## Contract

The repository file is `.opendustpan/execution.yaml`. A profile has the same block.
Keep new state under the namespace fence. Never wait for a peer installation.
Refuse missing evidence before any side effect.

### The execution block

The new domain package `internal/execution` holds the block, its decode and its checks, and
nothing else. No port and no public signature names a type of it, so it is not in `pkg/`
(ADR 272 decision 4). It imports `pkg/job` for `job.Step`. Add it to the `domain` list of `.golangci.yml`.

| Package | Holds | Imports |
| --- | --- | --- |
| `pkg/forge` | `BranchState` and `Protection` | None of the packages below |
| `pkg/job` | `Origin`, `ExecutionSource` and `Execution`, the evidence in the spec, `ExecutionRefusedError`, and the ports `executionResolver` and `revisionCheck`. `replay` finds the job of a key for each keyed start | `pkg/forge` |
| `internal/execution` | `Block`, `Parse`, `ParseNode` and the errors of a block | `pkg/job` |
| `pkg/unitsettings` | The selector and its checks | `pkg/job` |
| `internal/unitsettingssvc` | The implementation of `executionResolver` and `revisionCheck` | The packages above, `pkg/profile`, `pkg/forge` |

```yaml
execution:
  image: registry.example/tofu@sha256:<digest>
  commands:
    plan:
      - name: plan
        role: tool
        phase: plan
        args: [tofu, plan, -out=plan.bin]
        timeout: 30m
  timeouts:
    plan: 1h
```

- `image` is empty, or it has a registry host, a path and a digest. A tag alone is
  refused. A reference with no registry host is refused too, because a container runtime
  adds a default registry that the text does not show. The launcher accepts each image
  that the block accepts.
- A step timeout is from 1 second to 24 hours. The runner protocol counts in milliseconds
  and reads zero as the default.
- A hidden character is refused in each value, but not a line break or a tab. A reviewer
  approves these commands from a display.
- The rules of `pkg/job` for steps apply with no addition: a list can have only hooks, a
  step can have a longer timeout than its phase, and `env` can set `PATH`. A person who
  writes a block selects the commands, so these give no new power.
- `commands` has the keys `plan`, `apply`, `refresh` and `destroy`, the operation kinds
  of `pkg/job`. An operation kind that the block does not name uses the default steps of
  the tool, and the origin of that value is the tool default.
- A command has the fields of `job.Step` but `ChangesResources`, which the server sets
  with `job.MarkCustomSteps`. `job.ValidateSteps` checks each list. In addition,
  each list has at least one step for each phase of its operation kind, and no step of
  another phase. `job.DefaultPhases` gives the phases: `plan` has the plan phase, `refresh`
  has the apply phase, and `apply` and `destroy` have both.
- A drift check keeps its fixed steps and never uses the key `refresh`. The job service does
  not call the resolver for the purpose `job.PurposeDriftCheck`. So a missing source, a
  block with an image and stored steps do not stop a drift check. Its origin is `default`.
- `timeouts` has one limit for each phase, from 1 minute to 24 hours. A phase with no
  value has no limit of its own. Zero is refused. The limit covers the steps. The start
  allowance and the report time of `runner.LimitsFor` come on top of it.
- The block holds no expression and no secret marker. `${` in a value is refused, so a
  profile gives no secret to a command line.

```go
// Parse decodes the text of one repository file, or ErrInvalid or ErrLimit.
func Parse(text []byte) (Block, error)
// ParseNode decodes the value of the key execution of a profile document.
func ParseNode(n *yaml.Node) (Block, error)
```

`Block` has unexported fields and accessors. Only the two functions make one, so each
`Block` passed the checks. Both refuse an unknown key, a duplicate key, an alias, a merge key and
a tag. The tag `!` alone changes no value and is accepted. `Parse` refuses a second
document, and the decode of the profile does it for `ParseNode`.

The limit is 65,536 bytes. For a file, it counts the bytes of the file, before the decode.
For a profile, it counts the block as the YAML encoder of the server writes it. So the
other parts of the profile and the spacing of the block do not count. The encoder can
change a folded text. `ParseNode` reads the output of the encoder again and refuses a block
whose values differ, so a job never runs another command than the one that a person wrote.

In a profile, `execution` is a key of the document. A profile gives it only to a unit that
selects the profile as its source. An attached or imported profile with this block gives
its other values as before, and the answer has a note that the block is not used.

A change of the block can change where the secrets of a job go: a new command can send
them out. It is thus a routing change of ADR 202 decision 2, and the save needs
`profile:write` and `profile:open`. A new block and a deleted block count too.

`profile.RoutingChanges` compares the two blocks, and nothing else decides it. So each way
to put a block in place has the check: a save, a create (also a clone), a rollback, and a
move of a tag, also the move that a retraction makes. A retraction cannot make an older
block the newest one, because the newest revision is never retracted. An import never
gives a block to the importing profile. A restore of a deleted profile
follows the rule of a rollback: when the newest revision has a block, it needs
`profile:open` as well as `profile:manage`. The service reads that revision first, and the
store compares its number in the transaction of the restore.

On main, a refused save and a refused create write no denied entry. The pull request of
the block adds this entry in the service, as a rollback and a move of a tag have it. A
block that is not valid or is above the limit writes a denied entry too, with a fixed reason
and no text of the block.

The refusal is `RoutingError`, with the code `profile.routing-change-needs-open`. Its text
names `execution`, the missing action and, only when `execution` is in the list, the
reason: a command can send secrets to another place. The guide says the same in one sentence.

### The selector

`unitsettings.Settings` gets the field `Execution`:

| Field | Values | Empty means |
| --- | --- | --- |
| `source` | `default`, `profile`, `repository` | `default`: the tool default |
| `profile` | The stable ID of a profile | Not set. Required for `profile` |
| `branch` | A branch name, for `repository` | The default branch of the repository, only while it has protection |
| `requireProtectedBranch` | `true`, `false` | `false` |

The field is in the stored JSON record of the unit, so no table changes. The strict decode
of the record refuses an unknown value, and the start then fails closed. The API refuses a
value of `source` until the pull request that resolves it.

The server on main stores custom steps and does not run them. This change does not start
to run them. A start of a unit that stores steps and selects `profile` or `repository` is
refused. A start with the source `default` gives a note that names the stored steps and
the move command.

**The revision of a profile.** The unit names the profile, not a revision. Each start
reads the newest revision and stores its number in the job. This is the consequence of
ADR 438: a person with `profile:write` changes the commands of each unit that selects the
profile. The job never reads another revision. The settings of
the unit show the revision that a start would use now, and its origin "newest revision of
the profile". There is no option for a fixed revision. A deleted profile gives
`ErrSourceMissing`. The newest revision is never a retracted one (ADR 202 decision 3). The
resolver refuses a retracted one all the same, as defense in depth for damaged data.

**The actions.** The table is for PUT, DELETE, the bulk write and a write with an
idempotency key. A write with a key needs each action that its body can need.

| Change | Actions |
| --- | --- |
| Any difference in `Execution`, also through DELETE | `unit:manage` and `unit:define-steps` |
| The connection, the repository or the branch of the code location, while the source before or after the write is `repository` | `unit:manage` and `unit:define-steps` |
| A profile that the write names for the first time | Also `profile:read` on this profile |
| The block of a profile | `profile:write` and `profile:open` |

A reset of a unit that stores custom steps also needs `unit:define-steps`.

PUT replaces the record. A PUT with no `execution` on a unit that has one is refused with
400, and the text names the field. So a client that does not know the field cannot set the
source back to `default` without a message.

The route checks these actions. The service checks them again with an authorizer of its
own and the actor of the call. Each check has a comment that says that it is a layer.

### The resolver

The job service uses two private interfaces. The server supplies both from the same
settings service. Neither is an adapter that an embedder supplies to the server.
Their conformance suite lives in `internal/execution/executiontest` (ADR 272).

```go
// Package job.

// executionResolver gives the execution settings of one start. It opens no profile and
// delivers no credential.
type executionResolver interface {
	// Resolve returns the settings for a job with the unit and the operation of spec. It
	// returns an *ExecutionRefusedError when the source cannot be used.
	Resolve(ctx context.Context, spec *Spec) ([]Step, Execution, error)
}

// Execution is the part of the spec that tells how the steps run. Each value has its own
// origin: a block that names only plan gives an apply the default steps of the tool.
// NewExecution makes one and checks it. The zero value is the default of the tool.
type Execution struct {
	steps          Origin
	timeouts       map[PhaseKind]time.Duration
	timeoutsOrigin Origin
}

// Origin is the evidence. Each field is empty when the source does not have it.
type Origin struct {
	Source    ExecutionSource
	ProfileID string
	Revision  int
	Digest    string
}
```

The piece with the source `repository` adds the repository, the branch, the commit and the
protection to `Origin`. The change for the Kubernetes dispatch adds the image and its
origin to `Execution`, because a block with an image starts no job until then.

- The job service calls the resolver after it authorized the start and checked the gates,
  and before it makes the job. So a caller with no right to start a job learns nothing about
  the source. It does this for each start but a drift check, also when the request
  names the code location and the pool. The file comes from the repository of the unit settings. The code
  location of the request never changes where the file comes from.
- The port through which the resolver reads a revision has no method that opens a profile
  or runs a login. So no test counts the opens: the compiler refuses the call. The forge connection
  uses its own credential to read the file. That credential never goes to the job.
- The unit gave the right to use the profile at the selection, so the resolver does not
  check the person who starts the job. A read of the unit settings shows the profile ID,
  the revision and the digest. It shows the content of the block only to a caller with
  `profile:read` on the profile.

**The branch and its protection.** The protection is that of the Git host. The list of
protected branches in the source filter of the namespace has another purpose and does not
count. `pkg/forge` gets one method, with its conformance tests in each adapter:

```go
// BranchState returns the head of branch and its protection. An empty branch is the
// default branch of the repository. A host that does not tell the protection gives
// ProtectionUnknown. It returns ErrNotFound for a missing repository or branch.
BranchState(ctx context.Context, repo, branch string) (BranchState, error)

type BranchState struct {
	Name       string // the branch that the answer is about
	Commit     Commit
	Protection Protection // none, protected or unknown
}
```

The default pin is the protected branch (ADR 438 decision 3). An empty `branch` is thus the
default branch of the repository, and the Git host must report protection for it. Without
protection, or with a status that the server cannot read, the start is refused with
`ErrUnprotected`, and the text says to name a branch in the settings. A unit on a Git host
with no branch protection names its branch. The server never selects another branch.
With `requireProtectedBranch`, a named branch needs protection too: `ProtectionNone` and `ProtectionUnknown` are refused.

**The read of the file.** The path is a constant. The resolver reads the tree entries
`.opendustpan` and `execution.yaml` at the commit. It refuses an entry that is a symbolic
link or a submodule, then it reads the file at that commit with the limit.

### The job

`job.Spec` gets `Execution`, with the timeouts and the origin of each value. `specBody`
stores it. `Steps` holds the resolved steps, as now.

- Plan and apply are phases of one job. The job holds the steps of both, so the apply
  phase never reads the source again. An apply in a job of its own copies `Execution` and
  the steps from the job of its plan. If that job has no evidence, the apply is refused.
- Each phase, also the plan phase, checks that the revision of the job can be used. The
  server does this at the claim, the last point before a runner gets the steps, because a
  retraction can come after the start. A retracted revision or a deleted profile gives `ErrPlanRevision`. The
  server never takes a newer revision in its place. The check is a port, because
  `pkg/job` cannot import `pkg/profile`:

  ```go
  // revisionCheck tells if a phase can still use the profile revision of its job.
  type revisionCheck interface {
  	// Usable returns ErrPlanRevision for a retracted revision and for a deleted or
  	// unknown profile. Any other error means that the store did not answer.
  	Usable(ctx context.Context, ns namespace.Name, profileID string, revision int) error
  }
  ```

  - At the claim there is no request of a person. The job ends as
    failed with the fixed reason `ReasonPlanRevision`, which asks for a new job with a new
    plan. The job must not stay in the queue, and a second plan phase would not help. The
    entry names the server as the subject, the job, the source and the revision.
  - An apply in a job of its own gets 409 at its start.
  - A store that does not answer is not a refusal. The job stays in the queue, and the
    entry of the give-back has the code `revision-unread`.
- A start with an idempotency key first passes `preAuthorize` and `authorizeFields`, as
  now. If the key has a job, the server checks the start actions of the caller for the
  executor of that job, the unit ID, the hash of the request and the retention of the key.
  Only then it answers with that job, before it resolves the source. A difference gives
  the conflict of the key, as now. A retry changes nothing, so the server does not ask
  the policy, the agent mode, the freezes or the gates again. The comparison of a retry leaves `Execution` and the resolved steps
  out, because a push to the branch can change them between the two calls.
- The version of the phase operation (`job.PhaseVersion`) goes up by one, and
  `runner.AssignmentVersion` is the same number. A runner of an
  older version then does not get a job that has the new fields. No tag shipped a runner.
  After the first tag, only a job that uses the new fields gets a new version. A job with no `Execution`
  has the origin `default`.
- The assignment has the timeout of the phase. The launcher stops the running step at that
  time, with the grace period of the step, and starts no other step. The deadline in
  `runner.LimitsFor` is the lower one of the sum of the steps and the timeout with the
  grace period.
- No runner on main starts a container for a phase. A block with an image is therefore
  refused at the start with `ErrImageUnsupported`. The change for the Kubernetes dispatch
  gives the image to the runner, adds the image limits of a pool, and removes the refusal.

### Refusals

| Error | Status | Code | Audit reason |
| --- | --- | --- | --- |
| `ErrSourceMissing` | 409 | `execution.source-missing` | `source-missing` |
| `ErrStoredSteps` | 409 | `execution.stored-steps` | `stored-steps` |
| `ErrUnprotected` | 409 | `execution.branch-unprotected` | `branch-unprotected` |
| `ErrInvalid` | 409 at a start, 400 at a write | `execution.invalid` | `invalid` |
| `ErrLimit` | 409 at a start, 422 at a write | `execution.limit` | `limit` |
| `ErrImageUnsupported` | 409 | `execution.image-unsupported` | `image-unsupported` |
| `ErrPlanEvidence` | 409 | `execution.plan-evidence` | `plan-evidence` |
| `ErrPlanRevision` | 409 at a start, no status at a claim | `execution.plan-revision` | `plan-revision` |
| A write without an action | 403 | `access.denied` | `denied`, with the action |

A Git host that does not answer gives 503 and an entry with the outcome `failure`. The
next start can succeed.

The job service writes the entry of a refused start, so a trigger writes it too. It wraps the
error so that the handler writes no second entry. The entry has the
action of the operation, the unit as `Object` and `ObjectID`, the revision or the commit
as `Version`, and the source and the reason in `Reason`. A change of the selector is in
`Changes` of the entry `unit-settings-changed`.

### The API

The settings of a unit show `execution` with the selector, and the origin of each value.
The GET makes no call to the Git host, so it does not show the content of the file.
`GET …/settings/execution` resolves the source now. It answers the origin, the protection
of the branch and the block, or the error that a start would give. It needs `unit:read`,
and `profile:read` for the content of a profile block. The answer of a job shows the
`Execution` that it used.

### The move of stored steps

The stored steps are one list with no operation kind. The command names the kind:
`opendustpan unit move-steps <unit> --profile <profile> --operation <kind>`. The server
does no guess. It refuses a profile that has other commands for that kind. The same
commands count as moved, so a second run of the command does the part that is missing.

The command first writes the profile, then it clears the steps with the version of the
settings that it read. If the second write fails, the steps are in both places. The unit
still refuses the start, and the command says to run it again. It gives a
warning when the ID of the profile is not the one that the unit selects. It needs
`profile:write` and `profile:open` on the profile, and `unit:manage` and
`unit:define-steps` on the unit.

### Out of this change

- **The source of the rules.** No decision gives the path and the format of a rule file,
  and a profile has no block for rules. A selector with nothing behind it would let the
  server use the stored gates in silence. A change of its own adds the format, the
  resolver and the selector together, with `namespace:manage-gates` for the selector.
  The API of this change has no field for it, also not a field that is refused.
- **The candidate of a preview.** `operation-preview` reads a proposed file with `Parse`
  and the read of the file in this change. So the same checks refuse each other field, a
  profile reference included. It writes the entry of that refusal.
- **The image limits of a pool and the standard image.** See "The job".

### The pieces

Each piece is one pull request with its tests, and works alone:

1. `internal/execution`: the block, the decode and the limit. No route reads it yet, so the
   pull request says that no user can reach it (tasks 1.4 and 1.5).
2. The block in a profile, with the limit and the action at the write (task 1.9).
3. First the evidence and the timeout of a phase in the job, the launcher and the API. Then
   the source `profile`: the selector, its actions, the resolver, the retry, the refusals
   of a start and the API (tasks 1.1, 1.2, 1.3, 1.7, 1.8, 1.10 and 1.14).
4. The command that moves the steps (task 1.11).
5. `BranchState` in `pkg/forge` and its adapters (task 1.15).
6. The source `repository` (tasks 1.6, 1.12, 1.13 and 1.16).
7. The apply (task 1.17). It waits for the change that starts applies on runners.
8. The guide, the glossary term and the e2e step grow with pieces 2 to 7 (tasks 2.1 to 2.3).

## ADR check

See the proposal.
