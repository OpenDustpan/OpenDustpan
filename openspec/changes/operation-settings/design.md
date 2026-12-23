# Resolve execution settings

Use `unitsettings.Resolve` for defaults. Keep the effective values and
their origins in a private `resolvedSettings` value. Resolve settings
without opening credentials or running a login.

## Execution and failure handling

Apply unit and namespace defaults for each category without a selector.
An administrator sets separate selectors for execution settings and for
gate and approval rules. Keep selectors, the pinned branch, the preview mode and
platform limits outside the revision under review. Audit changes and show
the effective values and their origins in the API.

For each category, read only the selected source. Pin a profile by stable
ID and revision. Read repository files through the forge connection.
The unit pins the settings branch (default, the protected branch).
Under the [21 December decision](proposal.md#what-changes), require protection
for pinned execution settings only if the unit enables "require a protected branch".
This setting defaults to off. Show its effective value and the protection
status of the pinned branch in the API. ADR 438 records the change to
ADR 417 decision 3. An apply uses the commit SHA of its plan.
Read repository rules only from the protected branch.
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
   unexported type `proposedSettings`. It has only the image, the commands of
   the operation kind and the timeouts. Pool cancel grace in the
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
   - The path is clean and relative. A path with `..`, an absolute path, or
     a tree entry that is a symbolic link or a submodule is refused before
     the read.
3. **A proposed profile reference.** A profile reference in a proposed file
   is refused before any read, because decision 4 of ADR 417 keeps credential
   references in the trusted source. Defense in depth: the profile read also
   checks the access of the caller on the profile, so a later caller that
   skips the decode check still cannot read a profile that it cannot read.
4. **The trusted source.** The pool, the identity, the network access and
   the credential references come from the trusted source only. The resolver
   reads them from the trusted value, never from the candidate.
5. **Stored custom steps.** At operation start, refuse a unit that still
   stores custom steps and selects another execution settings source.
   Name the unit and give the single command to move the steps into its
   profile. Leave the steps in place and dispatch nothing. The command names
   its target profile. It gives a warning when the unit does not select that
   profile, because the steps then do not run.

## Contract

The repository file is `.opendustpan/execution.yaml`. It has the block
`execution` in the profile document format, with the image, the commands for
each operation kind and the timeouts. A profile has the same block.
The source of the execution settings and the pinned branch need `unit:manage`
and `unit:define-steps`. The preview mode needs `unit:manage`. The source of the
rules needs `namespace:manage-gates`. The move command needs `profile:write` on
the target profile, and `unit:manage` and `unit:define-steps` on the unit. The
write of an execution block in a profile needs `profile:write`, as on main.

Keep new state under the namespace fence. Never wait for a peer installation.
Refuse missing evidence before any side effect.

### The execution block

The new domain package `pkg/execution` holds the block, its decode and its checks. It is
in `pkg/` because `pkg/profile` and `pkg/unitsettings` use it.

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
    apply: 2h
```

- `commands` has the keys `plan`, `apply`, `refresh` and `destroy`, the operation kinds
  of `pkg/job`. An operation kind that the block does not name uses the default steps of
  the tool. The origin of that value is the tool default.
- A command has the fields of `job.Step` but `ChangesResources`, which the server sets.
  `job.ValidateSteps` checks each list. A block adds no second set of step rules.
- `timeouts` has one limit for each phase. The limit of a phase never lengthens the
  deadline of the pool.
- The block holds no expression and no secret marker. `${` in a value is refused, so a
  profile gives no secret to a command line.

```go
// Parse decodes the text of one repository file, or ErrInvalid or ErrLimit.
func Parse(text []byte) (Block, error)
// ParseNode decodes the block of a profile document.
func ParseNode(n *yaml.Node) (Block, error)
// CheckPath refuses a path that is absolute, not clean or outside the repository.
func CheckPath(p string) error
```

`Block` has unexported fields and accessors. Only the two functions make one, so each
`Block` passed the checks. The candidate of a preview has the same type: the block has no
field for a pool, an identity, a network or a credential. So `proposedSettings` holds one
`Block`, the commit and the digest, and nothing else.

### The selectors

`unitsettings.Settings` gets the field `Execution`:

| Field | Values | Empty means |
| --- | --- | --- |
| `source` | `unit`, `profile`, `repository` | `unit`: the stored steps, or the tool default |
| `profile` | The profile ID and the revision number | Not set. Required for `profile` |
| `branch` | A branch name, for `repository` | The protected branch of the code location |
| `requireProtectedBranch` | `true`, `false` | `false` |

The preview mode belongs to `operation-preview`, and adds its own field. The source of the
rules is a separate field, `Rules`, with the values `gates` (the stored rules, the
default), `profile` and `repository`.

Both fields are in the stored JSON record of the unit, so no table changes. The strict
decode of the record refuses an unknown value, and the start then fails closed.

### The resolver

```go
// Resolver gives the execution settings of one unit. It opens no credential.
type Resolver interface {
	// Resolve returns the block of the selected source with its evidence.
	Resolve(ctx context.Context, unit identity.Object, at Pin) (Resolved, error)
}
```

`Pin` is empty for a plan. For an apply, it holds the evidence of the plan: the source and
the commit SHA, or the profile ID and its revision. The job stores the evidence in its
spec at the start. The apply reads the job and never the branch.

| Error | Status | Code | Audit reason |
| --- | --- | --- | --- |
| `ErrSourceMissing` | 409 | `execution.source-missing` | `source-missing` |
| `ErrStoredSteps` | 409 | `execution.stored-steps` | `stored-steps` |
| `ErrUnprotected` | 409 | `execution.branch-unprotected` | `branch-unprotected` |
| `ErrInvalid` | 409 at a start, 400 at a write | `execution.invalid` | `invalid` |
| `ErrLimit` | 409 at a start, 422 at a write | `execution.limit` | `limit` |
| `ErrImageRefused` | 409 | `execution.image-refused` | `image-refused` |
| A selector with no action | 403 | `access.denied` | `denied`, with the action |

A Git host that does not answer gives 503 and an entry with the outcome `failure`. It is
not a refusal, and the next start can succeed.

Each denied entry has the action `unit:run-plan` or the action of the operation, the unit,
the source, the revision or the commit, and the reason. A change of a selector is a field
of the entry `unit-settings-changed`, as the other settings are.

### The pieces

Each piece is one pull request with its tests, and works alone:

1. `pkg/execution`: the block, the decode and the path check (tasks 1.4 to 1.6). No route
   reads it yet, so the pull request says that no user can reach it.
2. The block in a profile, with the size check at the write (task 1.9).
3. The selector of the execution settings and its actions, in the API and in the effective
   values (tasks 1.1 and 1.14).
4. The resolver for a profile, with the refusal of stored steps, and the start of a plan
   (tasks 1.3 and 1.8).
5. The resolver for a repository, the pinned branch and its protection (tasks 1.7, 1.12
   and 1.13).
6. The evidence in the job and the commit of an apply (task 1.10).
7. The command that moves the steps (task 1.11).
8. The selector of the rules (tasks 1.2 and 1.14).
9. The guide, the glossary term and the e2e step (tasks 2.1 to 2.3).

Publish the resolution contract before operation-preview and operation-job.

## ADR check

See the proposal.
