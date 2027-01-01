# Gates and access limits on state writes

This guide shows what the server checks before it lets a person's own OpenTofu
CLI or Pulumi CLI, or a call of the tool-neutral API, write state. It shows which writes the
server checks, the facts that a gate reads, what a refusal looks like, and what
the server records.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A gate or an access limit that nothing matches changes nothing. A server with no
gate and no access limit lets every write go on, as before.

## What you need

While the installation setting
[`freshAuthEnabled`](approval-rules.md#the-setting-freshauthenabled) is on, a
change of a gate, an approval rule or an access limit needs a console session
with a recent sign-in. A `PUT` or a `DELETE` with an access token then answers
`403` with the error code `mfa.fresh-step-required`. The setting is off by
default, and a change with an access token works. A read always works with an
access token. The commands below use a console session, which works in both
cases.

- The bootstrap admin token, in `$TOKEN` in the commands below.
- The URL of the server. In the commands below it is `http://127.0.0.1:8080`,
  the address of `opendustpan dev` ([Run a trial server](dev-server.md)). For a
  production server, use its HTTPS URL.
- A person who holds the role site administrator and who signs in with a
  password. If the installation has none, make the first administrator with
  [Make the first administrator](first-administrator.md). It has the
  commands for the local user and the one-time code.

Sign in with the password. The command keeps the session cookie in a file:

```sh
curl -c session.txt -X POST -H "Content-Type: application/json" \
  -d '{"userName":"alice","password":"<password>"}' \
  http://127.0.0.1:8080/api/dustpan/v1/sign-in/password
```

Read the session. The field `csrfToken` is the CSRF value, and the field
`subject` is the subject of the person:

```sh
curl -b session.txt http://127.0.0.1:8080/api/server/session
```

Each change sends the cookie, the CSRF value in the header `X-Dustpan-Csrf`
and an `Origin` header that equals the URL of the server:

```sh
curl -b session.txt -X PUT \
  -H "Origin: http://127.0.0.1:8080" \
  -H "X-Dustpan-Csrf: <csrfToken>" \
  -H "Content-Type: application/json" \
  -d '<body>' \
  http://127.0.0.1:8080/api/dustpan/v1/namespaces/dev/<path>
```

The commands in this guide call this form with the method and the body that
each step names.

## Try a gate

These steps use the namespace `dev` of `opendustpan dev` and a Pulumi stack
`web/prod`.

1. Make the stack with the token. A write of the Pulumi Cloud-compatible API
   takes the scheme `token`:

   ```sh
   printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
     -d '{"stackName":"prod"}' http://127.0.0.1:8080/api/stacks/dev/web
   ```

2. Make an approval rule that names the person. Send a `PUT` to
   `/api/dustpan/v1/namespaces/dev/approval-rules/review` with the body
   `{"count":1,"approvers":{"users":["<subject>"]}}`.

3. Make a gate that needs the rule for each delete. Send a `PUT` to
   `/api/dustpan/v1/namespaces/dev/gates/review-delete` with this body:

   ```json
   {
     "decisionPoint": "state.write",
     "condition": "context.operation.kind == \"delete\"",
     "outcome": "approval:review",
     "message": "Deletes need review",
     "mode": "enforce"
   }
   ```

4. Delete the stack. The server refuses the write with `403`, the code
   `gate.denied`, the rule and the ID of the decision record:

   ```sh
   printf 'Authorization: token %s\n' "$TOKEN" | curl -X DELETE -H @- \
     http://127.0.0.1:8080/api/stacks/dev/web/prod
   ```

5. List the gates with the token, to find the gate that refused the write:

   ```sh
   printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
     http://127.0.0.1:8080/api/dustpan/v1/namespaces/dev/gates
   ```

6. Delete the gate with a `DELETE` to
   `/api/dustpan/v1/namespaces/dev/gates/review-delete`. Then delete the stack
   again. The write goes on.

## What the server checks

The server checks a write at the point `state.write`. It runs the check before
the write, and before the OpenTofu CLI or the Pulumi CLI changes any resource.

| Write | Route | Operation kind |
| --- | --- | --- |
| The lock of an OpenTofu workspace | `POST /api/v2/workspaces/{id}/actions/lock` | `lock` |
| A force-unlock of a workspace | `POST /api/v2/workspaces/{id}/actions/force-unlock` | `unlock` |
| A restore of a state version | `POST /api/v2/state-versions/{id}/actions/restore` | `rollback` |
| The removal of a workspace | `DELETE /api/v2/organizations/{organization}/workspaces/{workspace}` | `delete` |
| The restore of a deleted unit | `POST /api/inventory/deleted-units/{tool}/{unitID}/restore` | `rollback` |
| The final delete of a deleted unit | `DELETE /api/inventory/deleted-units/{tool}/{unitID}` | `delete` |
| The lock of the OpenTofu HTTP backend | `LOCK /tofu/state/{namespace}/{workspace}` | `lock` |
| A force-unlock on the HTTP backend: an `UNLOCK` by a principal that does not hold the lock | `UNLOCK /tofu/state/{namespace}/{workspace}` | `unlock` |
| A state version with no lock on the HTTP backend (no `?ID=`, through the unlocked override) | `POST /tofu/state/{namespace}/{workspace}` | `unlocked-write` |
| The create of a Pulumi update: `pulumi up` and `pulumi import` | `POST /api/stacks/{organization}/{project}/{stack}/update` | `apply` |
| The create of a Pulumi refresh: `pulumi refresh` | `POST /api/stacks/{organization}/{project}/{stack}/refresh` | `refresh` |
| The create of a Pulumi destroy: `pulumi destroy` | `POST /api/stacks/{organization}/{project}/{stack}/destroy` | `destroy` |
| A Pulumi stack import: `pulumi stack import`, and `pulumi state delete`, `unprotect`, `move` and `rename` | `POST /api/stacks/{organization}/{project}/{stack}/import` | `state-import` |
| A restore of the checkpoint of a Pulumi stack version | `POST /api/stacks/{organization}/{project}/{stack}/restore/{version}` | `rollback` |
| A Pulumi stack rename: `pulumi stack rename` | `POST /api/stacks/{organization}/{project}/{stack}/rename` | `rename` |
| The removal of a Pulumi stack: `pulumi stack rm` | `DELETE /api/stacks/{organization}/{project}/{stack}` | `delete` |
| A Pulumi update cancel: `pulumi cancel` | `POST /api/stacks/{organization}/{project}/{stack}/update/{update}/cancel` | `unlock` |

OpenTofu writes a state version after it changed the resources. A refusal at
that time would leave resources that no stored state records. So the server
checks the lock, before any plan or apply. The lock request does not say if a
plan or an apply follows, so a gate at `state.write` stops both. The server
never refuses a state version of a client that holds a lock which passed the
check. A state version that names the lock, also a forced write, does not meet
the check again. An `UNLOCK` of the HTTP backend by the holder of the lock ends
its own lock and does not meet the check.

A write with a job token is different. A phase that did not pass the apply
decision can take the lock of its plan, but it cannot write state under that
lock. The server reads the job when the job token writes a state version or
declares one, also under a lock, and answers `403` with the code `gate.denied`.
No gate runs again. A phase that passed the apply decision writes under its
lock, also while a cancel of the job runs. A canceled job takes no new lock. See
[What the job can still do](job-cancel.md#what-the-job-can-still-do). The
TFE-compatible API gives an upload URL for a declared version. The server reads
the job again when the body of the upload ends, and it refuses the upload of a
job that ended. The answer is `403`, or `409` with the code `claim.ended` when
the claim of the job ended first.

The same rule holds for a Pulumi stack. A phase that did not pass the apply
decision can create, start and complete a preview. The server refuses the create
and the start of an update, a refresh or a destroy. So such a phase gets no
lease that writes a checkpoint. The server also reads the job at each request
with the lease of an update that a job started. The lease ends with the job.

An apply job cannot restore an older version. It can import a deployment, and the
content of this import can be old. The gates check the import as each other write.

A job token never changes the tags of a stack or a manual lock, in any phase. It
also never changes a grant, even when the person who started the job is an
administrator. The server answers `403` with the code `access.denied`, and the
audit entry of the refusal has the ID of the job.

A job acts only on what it started itself, in each phase:

- It starts and cancels only a Pulumi update that it created itself. The update of
  the person who started the job is not its own. The update of another job of that
  person is not its own.
- It writes state only under a lock that it took itself. Under a lock of that
  person, the write gets the answer of a locked workspace.
- It never restores an older state version. A person does this.

For an update or a restore, the server answers `403` with the code `access.denied`
and writes a denied `unit:write` entry to the audit log.

The text of a `403` for a job token says that the job token is the reason. It
names the action when an action is missing. The job token has a short list of
actions, and not the rights of the person who started the job. Do such a step
outside the job, with your own access token.

A job token acts as the person who started the job. The server also compares
the job. Only the job that took the lock can release it with a job token.
Knowing the lock ID does not change this.

- An ordinary unlock through the TFE-compatible API of a lock that does not
  name the job gets 403 with the code `access.denied`. The answer names
  the job that holds the lock or `another-principal` in place of a person.
  The audit log records a denied `unit:write` entry.
- An `UNLOCK` of such a lock through the HTTP backend is a force-unlock,
  even with the lock ID of the holder. The answer is 403 and the audit log
  records a denied `unit:write-forced` entry. The command `tofu force-unlock`
  shows the status code.
- The [routes of a job token](job-token-routes.md) exclude a force-unlock
  through the TFE-compatible API. The server answers 403 with the code
  `access.denied` and records a denied `caller:use-route` entry for the job.

For either API, a person with the right to end the lock must check the
resources and release the lock outside the job.

The TFE-compatible API sends no lock ID, so the server stores the access token
that took the lock. A job token has no stored token ID, so the server stores
the ID of its job instead. Only that token or that job writes a state version
under the lock. A state version or a restore from another token of the same
principal, or from another job, gets 409 with the code `workspace.locked`, and
the server writes a denied `unit:write` entry to the audit log. The refusal
comes before the check, and the server writes no version. OpenTofu shows the
error of a locked workspace:

```text
Error saving state: error uploading state: conflict Workspace ws-... is locked by User ...
```

The same rule applies to a `POST` of the HTTP backend that names the ID of
such a lock: it gets 423 with the lock info.

To write from the other token, end the lock first. The run of the token that
took the lock releases it when the run ends. If that run stopped, a principal
with `unit:write-forced` runs `tofu force-unlock`. Then the other token takes a
new lock and writes under it.

The HTTP backend stores the ID of the job too when a job token takes the lock.
A lock that the server cannot tie to a token or a job binds only the principal.
Examples are a lock that a session or the bootstrap token took, and a lock that
an access token took through the HTTP backend. Each state version of that principal under it meets the check, with
the access limit of the token that writes.

A lock that a tool holds when you save a new gate was taken under the old
gates. The new gate does not change it: the holder can write state versions
under the lock until it ends. The new gate applies at the next lock. So the
save of a gate at `state.write` answers 409 with the code `gate.held-locks`
when tools hold locks in its scope, and the answer lists each lock with its
holder and time. To save the gate, wait for the locks to end, or repeat the
save with `"acceptHeldLocks": true`. The audit entry of the save names each
held lock. See [Held locks](../reference/gate-config-api.md#held-locks).

A state version with no lock on the HTTP backend holds no lock that met the
check, so the server checks it before its write. OpenTofu sends it after the
apply, so a refusal can leave resources that no stored state records. The
refusal says so.

The first `LOCK` of a workspace that does not exist creates the workspace
before the check, because a gate reads the facts of a unit that exists. A
refused first lock leaves the workspace with no state and no lock.

The gates of the source stack decide a Pulumi stack rename. The new name has no
gates of its own before the rename. Each `pulumi cancel` meets the check: the
CLI sends an access token and no lease, so the server cannot tell the holder of
the update from another person.

The Pulumi CLI creates an update before it changes a resource, so a refusal at
the create leaves no change behind. The operation kind is the kind of the
route, not what the command does. A `pulumi up` that deletes each resource of
the stack has the kind `apply`. To stop each change of a stack, write a gate
that does not name one kind.

A `pulumi import` shows as `apply` too. The Pulumi CLI sends it to the route of
`pulumi up`. Some versions of the CLI also send the name of the command, but a
person can change that text, so the server does not use it for a decision. A
gate cannot tell the two commands apart. The server refuses to save a gate at
`state.write` that compares `context.operation.kind` with `import`, and the
message names `apply`.

A `pulumi preview`, and the preview that `pulumi up`, `pulumi refresh` and
`pulumi destroy` run first, write no state. They meet no gate and write no
decision record. So `pulumi up` can show its preview and then stop at the gate.
The Pulumi CLI marks such a preview with the option `dryRun`. The server keeps
the option with the update and refuses each save of state of that update with
`409`, so the option does not go around a gate.

The Pulumi CLI creates an update first and starts it with a second request. The
start gives the lease that saves state. The server checks the gates again at the
start when any input that the gate decision read changed: the actor and its
groups, the labels or the collection of the stack, the gates and policy
configuration, the target, the break-glass pass or the fact document. The start
uses the stored decision of the create only when every input matches. The server
always checks the current access limits of the start. When nothing changed, the
start writes no second decision record. A start with the token of a job always
meets the gates again.

The store compares the evaluated gate configuration in the transaction of the
start. When a gate edit commits between the check and the start, the start
stores nothing and the server checks the current inputs again. After three
changes of the configuration during one start, the server answers `503` with the
code `gate.unavailable`, and the update stays not started. Run the command
again.

A gate that refuses the start of an update by its creator ends the update as
canceled only when the stable ID of the creator's principal record matches the
caller. A subject alone is not enough, and an update that stores no stable
creator ID stays not started. The Pulumi CLI shows the message of the gate, the
code, the ID of the decision record and the path to read the record. The stack
is free for the next command. The server writes an audit entry with the ID of
the update and the reason of the end. A later start of that update answers `409`
with the same reason and the command that creates a new update. The server
saves the cancellation and the audit entry together. If either write fails, the
server logs the error and saves neither. The CLI still gets the refusal. The
server checks the gates again on the next start.

These refusals leave the update as it is:

- A gate refuses the start of an update that another person created, because the
  gate can let the creator pass.
- An access limit or the job model refuses the start. These checks apply to
  the caller at each start.
- A gate refuses a start with the token of a job, because a job must not end the
  update of a person.
- An evaluation fails, because the server cannot decide the gates.

An update waits at most 24 hours for its start. At 24 hours after its create, a
later start is refused with `409` and the code `update.expired`. The answer
shows the expiry time, the reason and the command that runs again to create a
new update. An authorized human attempt lazily finalizes the expiry: the server
ends the update as canceled and writes an audit entry with the expiry time and
the reason. A start with a job token or another machine credential leaves the
update not started. A later start of the ended update answers `409` and shows
the expiry, the reason and how to recreate the update. The rule holds for a
preview too. No background job ends an update.

A job token can use only a fixed list of actions on the unit of its job. The
list is shorter before the phase passed the apply decision (see
[Jobs and agents](../reference/code-rules.md#jobs-and-agents)). The server
answers `403` with the code `access.denied` to each other action before it
reads a gate.

A write with the token of a job is refused with `403`, unless it is one of two
writes. The first is the lock or lease of the plan of a phase that did not pass
the apply decision. The second is a write to a unit of its own job by a phase
that passed the apply decision. The access limits still hold for a job token.
Each other write with a job token is denied, also a write to a unit that the
job does not hold. Such a denial runs no gate and writes no decision record.

This rule also holds for the create of a Pulumi update, refresh or destroy. A
job in its plan phase can create a preview or a dry run only. The start of an
update with a job token meets the same check again, because the phase of the job
or the gates can change after the create. So a job token meets the gates two
times, and the server writes a decision record for each. The decision `allow` in a record is the
decision of the gate, not a proof that the update ran: a later check, for example
of a manual lock, can still refuse the start.

A job can cancel only its own Pulumi update. If a job tries to cancel the
update of a person or of another job, the server answers `403` and writes a
denied audit entry with the job ID. Use your own access token outside the job
to cancel that update. A job that is itself being canceled cannot use
`pulumi cancel`.

The lease of a Pulumi update that a job token started ends with the phase of
the job. The start stores the claim of that phase in the update. Each later
request with the lease (a renewal, a checkpoint, a journal batch, events and
the end) needs the same claim: the job is not ended, it is still in that
phase, no other runner took the phase, and the claim did not expire. Else the
server answers `401` and changes nothing. It writes the log line `lease refused:
job of update ended` and a `denied` audit entry with the job, the update and the
kind of the request: `renewal`, `checkpoint`, `journal`, `events` or `end`. The
server counts equal refusals in a short time in one entry. This rule holds for a
preview too. The start itself answers `401`, with a `denied` audit entry, when
the job has no live claim. A restore of a backup ends the lease too, because it
starts a new failover version of the namespace.

An `apply` whose lease ended this way may have changed resources that the state
does not hold. The update keeps the stack locked, and the server never ends it on
its own. Compare the resources with the state first. Then run `pulumi cancel` with
your own token to release the stack. The lease of an update that a person started
does not change.

A write with a job token that one of these two rules allows then meets the
gates of `state.write`, as the write of a person does. The server writes a
decision record for it, and a gate in `enforce` mode with the outcome `deny`
refuses it, also the lock of the plan. A job token cannot use a break-glass
pass.

The server cannot evaluate a gate for a job yet. So an enforced gate at
`state.write` or `change.propose` refuses the start of a job on its unit. An enforced
gate at `change.planned` or `change.apply` refuses only a job that changes resources.
A start with `edits` makes a commit in Git and changes no resource. So a gate at
`change.planned` or `change.apply` does not stop that commit. Use a gate at `change.propose` to stop it.
The server starts no apply and no destroy yet, so a start of one gets 422
`job.no-source` before the server reads the gates. The gates that refuse the start of
a job also refuse each claim of a phase of that job, when someone saved the gate after
the start. The refused
claim fails the job, with a reason that names the gate, and writes a denied
`runner:claim` audit entry. The job does not wait for the gate to go. To run
the change, a person deletes the gate and starts a new run. A gate in evaluate
mode refuses neither.

## What a gate reads

A gate at `state.write` is a Cedar expression over these facts. Name each fact
with the `context.` prefix:

| Fact | Meaning |
| --- | --- |
| `context.principal.kind` | `person` or `service`. A workload counts as `service`. The server refuses an unknown kind, an agent or a disabled principal before it checks the gates. The same refusal applies to every access-limit check of a unit, not only to `state.write`. The bootstrap token without a principal record counts as `person`. |
| `context.principal.credential` | `session`, `access-token`, `job-token`, `trust-token` or `server`. The value `server` is work that the server starts by itself. |
| `context.source.kind` | `cli` for a write through the API of a tool: the TFE-compatible API, the OpenTofu HTTP backend or the Pulumi Cloud-compatible API. `api` for a call of the tool-neutral API. |
| `context.unit.tool` | The tool code of the unit, `opentofu` or `pulumi`. |
| `context.unit.collection` | The collection of the unit, or an empty text. |
| `context.unit.labels` | The labels of the unit, as `key=value` texts. |
| `context.operation.kind` | The operation kind in the table above. |
| `context.document.truncated` | The fact paths that the server emptied to fit the facts into 256 KiB. At `state.write` the only path is `unit.labels`. An empty list means that the server emptied nothing. |
| `context.plan.available` | Always `false`: the CLI sends no plan. |
| `context.state.available` | `true` when the server read the current state and the new state for this write. The table below shows which writes fill it. For each other write it is `false`. |
| `context.state.resources` | The count of resource instances in the new state. A resource with `count` or `for_each` counts once for each index key. For a Pulumi stack, each entry in the resources of the state counts once. `0` when `context.state.available` is `false`. |
| `context.state.removed` | The instance addresses in the current state and not in the new state, sorted. An address has the index key of its instance, for example `aws_instance.web[1]` or `aws_instance.web["a"]`, so the removal of `web[1]` to `web[9]` shows when `web[0]` stays. An empty list when `context.state.available` is `false`. A resource block with no instance (`count = 0`) has no address. For a Pulumi stack, the entries are URNs. |

A gate that reads `context.state.resources` or `context.state.removed` must
also read `context.state.available` on the branch that evaluates the read. When
the flag is `false`, the two facts hold the zero value. The save checks
negation, `if` and the short-circuit branches of `&&` and `||`: a flag in
another branch or in another clause does not count. An unavailable value cannot
make a negative membership condition pass, so
`!context.state.removed.contains("x")` is refused.
`context.state.available && !context.state.removed.contains("x")` matches only
known state, and
`!context.state.available || !context.state.removed.contains("x")` matches
unknown state explicitly. The condition does not fail and the server does not
warn.

Name one fact or group after `context`. The server refuses a gate and an access
limit that use `context` as a whole value, for example `context == context`, also
inside a negation or a short-circuit branch, with the code `gate.invalid`. The
rule holds for each fact group and for each gate, including `state.write`.

### Which write fills which fact

| Write | `state.available` | `state.resources` and `state.removed` |
| --- | --- | --- |
| The restore of a state version (`rollback`, TFE-compatible API) | `true` | Filled from the current state and from the state version that the restore brings back |
| The restore of a state version when the client encrypted the current state or the restored state | `false` | Zero value: the server cannot read the resources of an encrypted state. The decision record warns: `state.* facts are not available: state is client-encrypted`. The restore goes on under the gates that apply |
| The restore of a deleted unit (`rollback`, tool-neutral API) | `false` | Zero value: a deleted unit has no current state |
| The lock of a workspace (`lock`) | `false` | Zero value: the new state does not exist yet |
| A force-unlock (`unlock`) | `false` | Zero value |
| The removal of a workspace or the final delete of a deleted unit (`delete`) | `false` | Zero value |
| A state version with no lock on the HTTP backend (`unlocked-write`) | `true` | Filled from the current state and from the state in the body. For the first state of a workspace, the current state is empty, so `state.removed` is empty |
| A state version with no lock when the client encrypted the current state or the state in the body | `false` | Zero value. The decision record warns: `state.* facts are not available: state is client-encrypted`. The write goes on under the gates that apply |
| A state version with no lock through the TFE-compatible API (`unlocked-write`) | `false` | Zero value: this version does not read the state of this write for the gates |
| The create of a Pulumi update (`apply`), refresh (`refresh`) or destroy (`destroy`) | `false` | Zero value: the new state does not exist yet |
| A Pulumi stack import (`state-import`). `pulumi state delete` and the other `pulumi state` commands of the table above are imports too | `true` | Filled from the current state and from the state in the body. For the first state of a stack, `state.removed` is empty |
| A restore of a Pulumi checkpoint (`rollback`) | `true` | Filled from the current state and from the version that the restore brings back |
| A Pulumi stack rename (`rename`), a `pulumi stack rm` (`delete`) or a `pulumi cancel` (`unlock`) | `false` | Zero value: the write holds no new state |

The facts `context.plan.available` and `context.cost.available` are always
`false` at `state.write`, because the CLI sends no plan.

The server reads both states in the same request, just before it checks the
gates, and it writes the facts that it read into the decision record. The restore writes only
if the current state version is still the version that the facts came from. The
store checks this in the same transaction as the write, so a write by the same
lock holder cannot slip in between. If another version became current after the
gate decision, the server refuses the restore with `409` and the code
`workspace.changed-concurrently`, and writes a denied audit entry. Repeat the
restore to decide again.

A state version with no lock on the HTTP backend works the same way. The
server reads the state in the body before it checks the gates, and writes it
only if the current state version is still the version that the facts came
from. Otherwise it refuses the write with `409`, and OpenTofu shows the
conflict. The read of the body has bounds: the size of one state version, a
depth of 100, 100000 resource instances and 30 seconds. The settings
`gates.stateFacts.maxBytes`, `gates.stateFacts.maxDepth`,
`gates.stateFacts.maxInstances` and `gates.stateFacts.readTimeout` show them.
A state over the bound of size, depth or instances is refused with the code
`gate.limit`. A state that the server cannot read, or cannot read in 30 seconds,
is refused with the code `gate.unavailable`. OpenTofu shows each refusal as
`403`, and the text says that resources may exist that no stored state records.
The body and the current state that the server reads count against the
memory limit of the bodies in flight (`--max-body-bytes-in-flight`), as the
body of any other write does. When that limit is full, the server answers
`503` with a `Retry-After` time, and the push can be tried again. When one write
needs more than the whole limit, the server answers `413`.

A Pulumi stack import and a Pulumi restore work the same way:

- **What the list holds.** `state.removed` holds each URN of which the new
  state has fewer resources than the current state. A resource with the mark
  `delete` or `pendingReplacement` is not a live resource. So a URN that keeps
  only such a resource is in the list too.
- **Bounds.** The size of one checkpoint, a depth of 100 and 100000 resources.
  The body of an import follows the body budget below. `state.removed` can hold 10000 URNs,
  with a total size of 131072 bytes and at most 1024 bytes for one URN. With URNs
  of 100 bytes, that is about 1300 resources. The settings that start with
  `gates.stateFacts.` show the bounds. They hold also when no gate reads the
  facts.
- **Refusals.** A body over the size bound gets `413`. A state over the bound of
  depth or resources gets `403` with the code `gate.limit`. A body that arrives
  too slowly follows the body budget below: `503` with `Retry-After` and no audit
  entry. A state whose resources the server cannot count gets `403` with the code
  `gate.unavailable`. One example is a state with the member `resources` two
  times. The text names the state and the reason.
- **A current state that the server cannot read.** The server refuses each import
  and each restore, also when no gate reads the facts. What to do depends on the
  reason in the text:
  - *The server cannot get its content.* Try again first, because the store can be
    down for a short time. If the error stays, the stored file is lost or damaged.
    The server log has the entry `stored state not readable` with the field
    `blob_key`. Copy that one file from `blobs/<key>` in a backup to `<key>` in the
    blob store. [This section](backup-restore-upgrade.md#fix-live-files-with-wrong-bytes)
    has the steps. If the copy has the same bytes, the file is good: check that
    `--max-checkpoint-bytes` is not below the size of the state. Do not run
    `opendustpan restore` for one stack: it takes every stack and workspace back to
    the time of the backup. Without a copy of the file, the server cannot bring this
    state back.
  - *Any other reason.* The stored file is complete, but the state is over a bound
    or the server cannot count its resources. A backup holds the same state, so it
    does not help. An import or a restore cannot replace this state. A `pulumi up`
    can, when its result is under the bound. Example: an output has more than 100
    levels. Make the output flat, run `pulumi up`, and import again.
  - Do not import the state into a stack with another name with `--force`. The next
    `pulumi up` can then delete the resources of the first stack.
- **A URN with a hidden character.** The server refuses a write that takes such a
  URN out of the state, because no gate can compare it.
- **A state that changed.** The server writes only over the state that the gates
  read. When another update saved a state in between, the server refuses the
  write with `409` and adds an audit entry. The text says to run the command again.
- **Memory.** The stored states that the server reads count against
  `--max-body-bytes-in-flight` too, until the write ends. When that limit is full,
  the server answers `503`, and you can try again. A write that needs more than the
  whole limit gets `413`. A restore reads two states, and each can need three times
  its size. So a restore of very large states can need six times
  `--max-checkpoint-bytes`.

This condition stops an import or a restore whose new state lacks one resource:

```text
context.state.available && context.state.removed.contains("urn:pulumi:prod::shop::aws:rds/instance:Instance::orders")
```

The condition compares URNs only. It does not see a new state that keeps the URN
and has another cloud resource behind it, for example another `id`.

A state that the client encrypted is a known condition, not an error: the
restore goes on, `context.state.available` is `false`, and the warning above is
in the decision record. The server reads a state as encrypted only when it is
exactly the encryption envelope of OpenTofu: the members `meta`,
`encrypted_data` and `encryption_version` with the value `v0`, and the plain
`serial` and `lineage`. A document that has the member `encrypted_data` and any
other shape is refused as not valid, so a plaintext state never reads as
encrypted and a state the server cannot classify never reads as plain.

The server refuses a restore when it cannot read one of the two states for
another reason: the store fails, the state holds a resource or an instance
entry that the server cannot read, or the state is above a limit. A state above
the size limit (`--max-state-bytes`), or with more than 100,000 resource
instances, gives the code `gate.limit`. Any other failure gives
`gate.unavailable`. Each refusal writes a denied audit entry. No gate sees an
empty fact for such a state. A server that runs with the gates off reads no
state for a restore.

The decision record of a restore holds `state.available`, `state.resources` and
`state.removed` under the facts of the unit, so a person can see which facts a
gate used.

This gate body denies an unlock:

```json
{
  "decisionPoint": "state.write",
  "condition": "context.operation.kind == \"unlock\"",
  "outcome": "deny",
  "message": "Unlocks are denied"
}
```

A condition without the `context.` prefix does not parse. The request
`PUT /namespaces/acme/units/by-name/pulumi/web%2Fprod/gates/x` with the
condition `operation.kind == "unlock"` answers 422:

```json
{
  "message": "the gate configuration is not valid: unit/acme/pulumi/web%2Fprod/x: parser error: parse error at <input>:1:10 \".\": invalid primary",
  "code": 422,
  "errorCode": "gate.invalid"
}
```

The object in the message is the scope key of the gate, then its ID. It changes
with the scope of the gate. The rest of the message is the same at each scope:

- A namespace gate: `namespace/acme/x`.
- A collection gate: `collection/acme/payments/x`.
- A unit gate: `unit/acme/pulumi/web%2Fprod/x`.

A gate that needs a plan fact refuses such a write, because
`context.plan.available` is `false`.

The message of a gate can name a fact in double braces, for example
`Writes to {{unit.collection}} are frozen`. A message that names a path that is
not a fact stops the write with the error `gate.rule-failed`.

An access limit is one Cedar `forbid` policy over the principal, the action and
the unit. The server checks it with the action of the route, for example
`unit:write` for a lock. A limit names a principal and a group by the stable
ID of the record, for example `OpenDustpan::Principal::"prn-..."` and
`OpenDustpan::Group::"grp-..."`, never by a subject or a name. A principal that
someone made again with the same subject has a new ID, so it does not meet a
limit that names the old principal. A rename of a group changes no limit. The
server refuses to save a limit that names a principal ID or a group ID that no
record has, with the code `gate.invalid`. The
server shows the ID of each principal and group in its API. The server knows the time of the last authentication only for a
session. A session of a break-glass account is outside the access limits, and
an access token of that account is not.

An access limit covers each object in its scope. A limit of the installation
covers every object of the server. A limit of a namespace covers the namespace
and its profiles, collections and units. The server checks the limits after the
grants, on each API that checks a grant.

The server cannot evaluate a limit yet for an agent. A limit that covers the unit
refuses each agent, with the code `gate.limit-principal`. The text of the limit
does not matter. The message names the limit, and the refusal has a decision
record. To let agents continue, put the limit on a scope that does not hold their
units.

A job keeps the limits of the person who started it: the server checks them again
before it gives the job its token. A session of a break-glass account can start a
job under a limit that matches the account. The job then gets no token, because
the check has no session of the account.

The server refuses an action when it cannot read the limits, also when no limit
exists. A unit that the inventory does not know yet, for example a unit that the
request makes, has no collection. Only the limits of the installation and of the
namespace cover it.

A list of namespaces leaves out each namespace whose read a limit forbids, and its
total does not count it. This holds for `GET /api/server/namespaces` and for
`GET /api/dustpan/v1/me/access/objects`. The second list also leaves out each
collection and unit that it would name and whose read, or whose action in the
request, a limit forbids. A limit on the read of a namespace does not hide its
collections and units there, as it does not refuse their read. But the second list
leaves out the namespace itself, also when you ask for units and your grant is on the
namespace.

When the second answer has `"all": true`, it shows what the grants give, and a limit
can still refuse an object. `excluded.namespaces` can name a namespace in which a limit
forbids the action of the request. It never names a namespace whose read a limit forbids.

A namespace has no collection and no labels. So a limit on units with no collection
also matches a namespace in the second list, and the list then leaves it out.

The lists of the stacks and workspaces, of the deleted ones, of the collections and of
the dependents of a unit leave out each object whose read a limit forbids. The answer
for dependents still counts such a unit in `hidden`, as it does for a unit that you have
no grant on. The list of the change orders leaves out each order with a stack or a
workspace on which a limit forbids `changeorder:read`, and counts it in `leftOut`.

The lists of the profiles, of the deleted profiles and of the label keys of the profiles
leave out each profile on which a limit forbids `profile:read`.

An access review shows each grant, also a grant on an object that a limit hides from the
caller. The audit log shows each entry of its namespace, also an entry about such an
object.

The access-limit context also carries the token claims of the run when the
request uses a job token: `context.ref`, `context.refProtected` and
`context.eventSource`. For a call that does not use a job token, or for a job
token with no job claims, these fields are `""`, `false` and `""`.

For example, this limit allows a state write from a job token only when the run
came from a protected ref:

```text
forbid(principal, action == OpenDustpan::Action::"unit:write", resource)
when { context.principal.credential == "job-token" && not context.refProtected };
```

**Before you save a limit that takes `unit:write` from jobs, wait for the running
jobs, or cancel them and wait for their end.** The limit also holds for a job
that applies at this time, and for the last state write of a canceled job. The
server refuses that write, so the state can miss resources that the job created.
A Pulumi update that started before the limit writes with its own lease, so the
limit does not stop its writes.

A limit can test the group of the principal: `principal in
OpenDustpan::Group::"grp-..."`. The right side of that test must name a group: one
group entity, or a set of group entities. The save refuses any other right side
with `400` and the code `gate.limit-membership`, for example `principal in
resource.owners`. The server cannot check a change of the members of a group
against such a limit, so it refuses to store one.

A limit can name a group only when its author may manage groups with
`server:manage-groups`, or is the bootstrap administrator. Otherwise the save
answers `403` with the code `gate.limit-group-reach`. When the server cannot
decide, the save answers `503` with the code `gate.unavailable`. The server
checks each save of a limit, whatever the route. The save refuses a
limit that names a group ID that no group has, with `422` and the code
`gate.invalid`. A principal with no record, for example the bootstrap
administrator, has no ID: its subject is the ID that a limit names.

### Limits and the work of the server

The server starts some work by itself. The policies read this work with the
credential `server`, and no client can present that credential:

- **Housekeeping.** A limit holds for a [housekeeping
  principal](../explanation/housekeeping-principals.md) only when its text holds
  the value `"server"`. A limit that forbids an action to every service does not
  stop the housekeeping. Write the value with `==`: a pattern such as
  `like "serv*"` does not count. The value counts in each comparison, also with
  another fact such as `context.unit.collection`.
- **A start that the server makes for a trigger.** It runs as the service
  principal that the trigger names. Each limit holds for it, also a limit that does
  not name `server`.

For example, this limit of the installation stops the sweep of inactive access
tokens, and each other call of the server for that action:

```cedar
forbid (principal, action == OpenDustpan::Action::"server:manage-token-policy", resource)
when { context.principal.credential == "server" };
```

Each stopped run writes a `denied` entry in the audit log. The server refuses to
save a limit that names a housekeeping principal by its ID and not the value
`"server"`, with the code `gate.invalid`, because that limit would never hold. To
leave the server out of a limit for machines, add
`context.principal.credential != "server"` to `when`.

After its last look at a write-back job, the server does not repeat a cleanup that
a limit stopped. The branch and its review request stay, also when the limit no
longer exists. The `cleanup` object of the job then has the state `kept` and the
reason. Close the review request, if there is one, and delete the branch on the
Git host.

### A limit must leave a person who can delete it

The save refuses a limit that leaves nobody who can manage the gates of its
scope, with `422` and the code `gate.invalid`. The action is
`installation:manage-gates` for a limit of the installation and
`namespace:manage-gates` for a limit of a namespace. The server checks two
things:

- The limit alone does not refuse the action to every person with a sign-in of
  the last 5 minutes. `forbid (principal, action, resource);` does, and a limit
  on every session does too. The server tries a person in no group, in each
  group that the limit names, in all of them, and in all but one.
  `context.authAgeSeconds < 900` lets a person in for the 5 minutes, and
  `context.authAgeSeconds < 60` does not, so the server refuses it.
- One person who holds the action through a grant can still use it, with this
  limit and the limits that are stored. A disabled person, a break-glass account
  and a temporary administrator do not count. When no person holds the action,
  the server checks the caller with its own credential, and refuses the limit of
  a temporary administrator. An access token has no recent sign-in. So on a new
  installation, give a person the role `site-administrator` before you save a
  limit on `context.authAgeSeconds`. The server asks about at most 500 persons.

To pass the check, name the actions that the limit forbids, or except a group
that has an administrator:

```text
forbid (principal, action, resource)
unless { principal in OpenDustpan::Group::"grp-..." };
```

A limit of a namespace, a collection or a unit cannot name
`installation:manage-gates`, because it never holds for the installation.

When another limit changes during the save, the save answers `409` with the code
`gate.version-conflict` and stores nothing. Send it again.

The server checks this at the save only. A later change can still leave nobody,
for example when the last administrator leaves the group. The server also does
not check that a person can sign in: a person with a role counts, also with no
password and no identity provider. If no one can delete a limit, sign in with a
[break-glass account](break-glass-accounts.md): its session is outside the access
limits, so it can delete the limit.

## What a refusal looks like

A refusal always answers 403 on the OpenTofu routes. So OpenTofu does not read
it as a held lock, does not retry it, and holds no lock. The message holds the
message of each gate that matched, the error code and the ID of the decision
record.

The TFE-compatible API answers a JSON:API document:

```json
{
  "errors": [{
    "status": "403",
    "code": "gate.denied",
    "title": "forbidden",
    "detail": "Writes to opentofu are frozen. (error gate.denied, decision record gdr-yzimt6xg4xkiu4ewx7ng)"
  }]
}
```

`tofu plan` and `tofu apply` print the text:

```text
Error: Error acquiring the state lock

Error message: forbidden

Writes to opentofu are frozen. (error gate.denied, decision record
gdr-yzimt6xg4xkiu4ewx7ng)
```

The OpenTofu HTTP backend answers 403 with the same text as a plain-text body:

```text
Writes to opentofu are frozen. (error gate.denied, decision record gdr-yzimt6xg4xkiu4ewx7ng)
```

A refused state version with no lock starts with this sentence: "The server
refused this state version, so resources may exist that no stored state
records."

When this occurs at the end of `tofu apply`, OpenTofu writes the new state to
`errored.tfstate` in the working directory. Keep this file. Do not run `tofu
apply` again first. When the cause of the refusal is gone, run:

```sh
tofu state push errored.tfstate
```

A write with no lock is also refused when the server does not get the whole
state in 30 seconds. To upload a large state on a slow connection, use the lock.
Do not set `-lock=false`.

OpenTofu does not print the body of a 403 from the HTTP backend. It prints one
of these texts:

| Command | Text |
| --- | --- |
| `tofu plan`, `tofu apply` (the lock) | `Error acquiring the state lock` and `HTTP remote state endpoint invalid auth` |
| `tofu state push -lock=false` | `Failed to persist state: HTTP error: 403` |
| `tofu force-unlock` | `Failed to unlock state: Unexpected HTTP response code 403` |

The Pulumi Cloud-compatible API answers 403 for each refusal, in the error
shape of the Pulumi CLI with the code of the catalog:

```json
{
  "message": "Writes to pulumi are frozen. (error gate.denied, decision record gdr-yzimt6xg4xkiu4ewx7ng)",
  "code": 403,
  "errorCode": "gate.denied"
}
```

The Pulumi CLI prints the status and the message:

```text
error: [403] Writes to pulumi are frozen. (error gate.denied, decision record gdr-yzimt6xg4xkiu4ewx7ng)
```

`pulumi up`, `pulumi refresh` and `pulumi destroy` show their preview first.
After the refusal, the server has no update for the command and the stack is not
locked. To read why the server refused, use the ID of the decision record in the
message (see [Read a decision record](decision-records.md)).

`pulumi stack import` and the `pulumi state` commands add the prefix
`could not import deployment:`. A refused `pulumi cancel` leaves the update
running, so the stack stays locked.

To free a stack when a gate refuses `pulumi cancel`, a person who may change
the gates of that stack edits the gate or deletes it. For example, the person
sets the `unless` clause of the gate to `context.operation.kind == "unlock"`.
Then `pulumi cancel` works again. The audit log records each change of a gate.

The server log has the line `state write refused` with the unit, the error
code, the ID of the decision record, the job ID (`job`) and the phase name
(`phase`). The job ID and the phase name come from the job record of the
server, for a write with a job token. For a write by a person, and for a job
token whose job the server cannot read, both fields are empty. The audit log has a `denied` entry
with the action of the write and the unit (see the [audit log](audit-log.md)).

### A job token refusal

Some job token writes are refused before the gates, by the authorization
rule of the job token:

- A write to a unit other than the unit of the job answers `403` with the
  text `job token is for one unit only` on the OpenTofu HTTP backend, and
  `403` with the code `access.denied` on the TFE-compatible API.
- A write with the token of a job that ended answers `403` with the text
  `permission denied` on the OpenTofu HTTP backend, and `404` with the code
  `workspace.not-found` on the TFE-compatible API.

A job token write that the job rules of the state write guard deny answers
`403` with the code `gate.denied`. The text is the same for each of these
denials:

```text
The credential of the caller may not make this write.
```

The text does not name the unit or the phase. The refusal has no ID of a
decision record. The server log line `state write refused` gives the unit, the
code, the job ID (`job`) and the phase name (`phase`) when the token has a
claim to a job, and the gate messages (`messages`). A gate message in the
log has no control or format characters, and the log cuts a message to 256 characters.
The audit log has a `denied` entry for the write (see the
[audit log](audit-log.md)).

A job token write that a gate denies answers like the write of a person: the
message of the gate, the code `gate.denied` and the ID of the decision record.

The tool-neutral inventory API answers `{"code": <status>, "message": "..."}`
with the same message text. It answers 403 for a deny or an access limit, 409 for
a gate in error, and 503 when the engine does not answer.

| Error code | Meaning |
| --- | --- |
| `gate.denied` | A gate in `enforce` mode denies the write, or an approval outcome matched. |
| `gate.limited` | An access limit forbids the call. The message names the limit and the decision record, on each API. The ID of a limit holds its scope. So a caller with a grant only on a unit can see the name of its collection. |
| `gate.limit-principal` | An access limit covers the object, and the server cannot evaluate a limit for this kind of principal yet. |
| `gate.rule-failed` | A gate gave an error, or its message cannot render. |
| `gate.unavailable` | The policy engine did not answer. |

## Facts that the server fixes when a job starts

The server fixes some facts of a job at the start and keeps them in the job
record. One fact is `refProtected`. It is `true` when the code location of the job
has a Git host connection and its ref is an exact entry of `protectedBranches` in the source
filter of the namespace. The ref can come from the start body or from the
settings of the unit.

- The caller cannot set `refProtected`. A start body that has the field gets
  `400` with the code `job.invalid` and the text `Unknown field refProtected.
  The server sets this fact.`, and the server makes no job.
- The server reads the source filter at the start only. A later change of the
  filter does not change a job that already started.
- A branch name is exact. The entry `release/1` does not match `release/10` or
  `release/1/x`, and a glob such as `release/*` is not a valid entry. The
  match is case-sensitive.
- A location with no `connection` never counts as protected, also when the `ref` has
  the name of a protected branch. The server has no Git host to ask what the `ref`
  names, so the `ref` is only a text of the caller.
- A pinned revision never counts as protected. A start that names a `revision`
  in the location gets `"refProtected":false`, also when the `ref` is a
  protected branch, because the runner checks out the commit and not the
  branch.
- A commit that the server got from a protected branch keeps
  `"refProtected":true`. The server checks that the `ref` is the name of a
  branch. A tag with the name of a protected branch refuses the start with `422`
  and the code `job.ref-not-found`.
- If the server cannot read the filter, it refuses the start with `503`, the
  code `job.source-filter-unavailable` and the text `Source filter of
  <namespace> is not available. Retry the start.` It does not start a job as
  not protected, and the audit log records the refusal.
- The job answer always shows the field: `"refProtected":true` for a job from
  a protected ref, and `"refProtected":false` for every other job.

To try it, you need the workspace `net`, the runner pool `ci` and a Git host
connection in the namespace. `$CONNECTION` is the ID of the connection. The
repository `acme/infra` has the branches `main` and `feature/x`. If one is missing, the start is refused with its own error. Set one
protected branch, start two jobs and read the answer of each:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -X PUT -H @- -H "Content-Type: application/json" \
  -d '{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}' \
  http://127.0.0.1:8080/api/dustpan/v1/namespaces/$NAMESPACE/source-filter
printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci","location":{"connection":"'"$CONNECTION"'","repository":"acme/infra","ref":"main","directory":"net"},"reason":"check"}' \
  http://127.0.0.1:8080/api/dustpan/v1/namespaces/$NAMESPACE/jobs
```

Send the same start with `"ref":"feature/x"` for the second job. The first
answer shows `"refProtected":true`. The second answer shows
`"refProtected":false`.

## Outcomes

- `deny`: the write is refused.
- `approval:<rule>`: a CLI cannot wait for people, so the write is refused. The
  message names the rule and the unit.
- `warn`: the write goes on. The warning is in the decision record only.
- A gate in `evaluate` mode is evaluated and recorded, and has no other effect.
- A gate in error stops the write when it is in `enforce` mode. A gate with
  `onError: skip` counts as no match. A gate in `evaluate` mode stops nothing.
- When the policy engine does not answer, a gate in `enforce` mode refuses the
  write. A gate with `onError: skip` counts as no match instead. The write goes
  on only when each gate in `enforce` mode that holds for the write has
  `onError: skip`. The decision record then shows each of these gates with
  `error` and `skipped`. When the engine does answer about some of the gates,
  each of these answers decides as usual.
- A person can get a [break-glass pass](gate-break-glass.md) for a write that the
  server refused because the engine did not answer.
- The server fails closed for each other fault, also when each gate has
  `onError: skip`: a store error, an unknown value, a policy engine whose answer
  is not valid, and a read of the state that fails. A state that the client
  encrypted is a known condition and not a fault. An access limit never skips.

## The decision record

Each check writes one decision record with an ID that starts with `gdr-`. The
record holds the time, the principal, the version of the fact schema
(`state.write/1.0`), the facts of each unit with their SHA-256, each gate that
the server evaluated with its version, mode and result, the approval
requirements, the warnings and the result: `allow`, `warn`, `awaiting-approval`,
`deny` or `error`. A refusal by an access limit shares one record with the
refusals of the same principal, action and limit within 60 seconds. The record
keeps a count.

## Check that the gates are on

The capabilities document shows the effective value of the gates to a
signed-in caller with the action `caller:read`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- https://dustpan.example.com/api/dustpan/v1/capabilities
```

```json
{
  "apiVersion": "v1",
  "installationKind": "production",
  "stateWriteGates": {
    "mode": "on",
    "reason": "the store keeps gates: the server checks the write paths in checked, and does not check the write paths in unchecked yet",
    "checked": [
      "opentofu.tfe.lock",
      "opentofu.tfe.force-unlock",
      "opentofu.tfe.rollback",
      "opentofu.tfe.delete",
      "opentofu.tfe.state-version-without-lock",
      "opentofu.http.lock",
      "opentofu.http.force-unlock",
      "opentofu.http.unlocked-write",
      "inventory.restore",
      "inventory.purge",
      "pulumi.import",
      "pulumi.restore",
      "pulumi.rename",
      "pulumi.delete",
      "pulumi.cancel",
      "pulumi.update"
    ],
    "unchecked": []
  }
}
```

Each write path is `<tool>.<api>.<operation>`, or `inventory.<operation>` for
the tool-neutral inventory API:

| Write path | Write |
| --- | --- |
| `opentofu.tfe.lock`, `opentofu.tfe.force-unlock` | The lock and a force-unlock through the TFE-compatible API |
| `opentofu.tfe.rollback`, `opentofu.tfe.delete` | A restore of a state version and the removal of a workspace |
| `opentofu.http.lock`, `opentofu.http.force-unlock` | The `LOCK`, and an `UNLOCK` by a principal that does not hold the lock, on the HTTP backend |
| `opentofu.http.unlocked-write` | A state version with no lock on the HTTP backend |
| `inventory.restore`, `inventory.purge` | The restore and the final delete of a deleted unit |
| `opentofu.tfe.state-version-without-lock` | A state version with no lock through the TFE-compatible API |
| `pulumi.update` | The create of a Pulumi update, refresh or destroy. A preview meets no gate |
| `pulumi.import`, `pulumi.restore`, `pulumi.rename`, `pulumi.delete` | A Pulumi stack import, restore, rename or `pulumi stack rm` |
| `pulumi.cancel` | A Pulumi update cancel |

The list `unchecked` holds the write paths that this version does not check. It
is empty when the gates are on. With the gates off, `checked` is empty and
`unchecked` holds every write path.

The two SQL stores keep gates, so `opendustpan serve` always runs with the
gates on. The gates are off only for a program that embeds the server with a
store that keeps no gates. Then `mode` is `off`, the reason names the store,
and no write is checked. The `store` of `opendustpan serve` must keep gates, so
a build of the binary with a store that keeps none does not compile. At each start, such a server writes the line
`state.write gates: off` with the reason to the log, and one audit entry in the
`@server` scope with the key `state.write gates`, the value `off` and the
reason.

The server does not start when the store keeps gates and the server cannot
check them, for example with no inventory reader. A runner claim follows the
same rule as a write from a CLI: with the gates on, an enforced gate refuses
the claim, and with the gates off, no gate covers a unit.

## Approvers and dev signatures

An approval rule can lose every approver. The server then stores the value
`!no-approver` for its users, and the gate refuses the write that the rule
covers. It does not skip the rule and does not fail the whole scope with an
error. The requirement stays open until a person changes the rule.

On a production installation, the server never counts a signature whose subject
is a dev subject, also when the signature is already in the data. A dev-only
rule is unmeetable on production, so it denies at once instead of waiting for
an approval that never arrives.

The server reads the installation kind once for each write, before it reads
any gate. If it cannot read the kind, or the database holds another kind than
the server, it refuses the write and writes no decision record. The refusal is
still in the audit log. Retry the write after the server recovers.

## Limits of this version

- The [gate configuration API](../reference/gate-config-api.md) stores gates and
  access limits for a namespace, a collection and a unit. It stores path sets, and a gate at `state.write`
  cannot read one. It stores ownership rules, and the server does not evaluate them yet.
- A route reads one decision record by its ID (see
  [Read a decision record](decision-records.md)). The answer is `404` with the
  code `gate.not-found` for an ID that you cannot read.
- A person can pass a gate in error one time (see
  [Pass a gate in error with a break-glass](gate-break-glass.md)). The `cloud`
  block of OpenTofu and the Pulumi CLI cannot send the header of the pass. For
  them, read the gate with
  `GET /api/dustpan/v1/namespaces/{namespace}/gates/{id}` and save it again.
- An approval default does not apply at `state.write`.
