# Run triggers

This guide shows how to save a trigger on an OpenTofu workspace, list the
triggers and fire one by hand.

A trigger is a rule of one stack or workspace that starts a plan of that stack
or workspace. A trigger has one kind:

- [`follows`](follows-triggers.md) declares a dependency on another stack or workspace.
  An apply on the source does not yet start a plan.
  A workspace of OpenTofu can follow a stack of the Pulumi CLI, and the reverse.
- [`schedule`](schedule-triggers.md) specifies the times for a plan.
- `review-request-push`: specifies a push to a review request that changes
  the code of the stack or workspace.

A trigger starts a plan and nothing else. It cannot start an apply, a refresh or
a destroy. The plan is a job like any other job, so the gates, the approval
rules, the change freezes and the manual locks of the namespace apply to it.

To save a trigger that is on, or to fire a trigger, the namespace needs a
runner pool with the purpose `jobs`. Without one, the server refuses the save or
the fire with 409 `runner.pool-required` and writes a denied audit entry with
that code. Use the [command to make a pool](runner-pools.md#make-a-pool), then
save or fire the trigger again. The fire checks the pool again, because a person
can delete the last pool after the save. A save with `"enabled": false` needs no
pool.

## What this version does

This version saves, reads, lists, replaces and deletes triggers of all three
kinds, and fires a trigger by hand. A trigger starts a plan in this version only
when a person fires it. The server keeps the other starts for later: a `follows`
trigger does not yet start a plan after an apply, a `schedule` trigger does not
yet start a plan at its times, and a `review-request-push` trigger does not yet
start a plan on a push. The server refuses a loop of `follows` triggers when you
save one, so a trigger that you save now cannot make a loop later.

A plan job for a Pulumi stack runs `pulumi preview`. Read the preview in the step log.

## Who can do what

Each trigger request needs `namespace:read` on the namespace and `unit:read` on the
target stack or workspace. The table gives the other actions you need.

| Action | Other permissions |
| --- | --- |
| Read or list triggers | None |
| Save or replace a trigger | `unit:manage` and `unit:run-plan` on the target. For `follows`, you also need `unit:read` on the source. |
| Delete a trigger | `unit:manage` on the target |
| Fire a trigger | `unit:run-plan` on the target. If you give a code location, you also need `unit:define-steps` on the target, and `namespace:use-git-host-connection` on the namespace when it has a `connection`. |

The built-in role `admin` of a namespace holds these actions. A caller who
lacks `unit:read` gets 404, the same answer as for a trigger that does not
exist. A caller who can read but lacks an action gets 403.

## The last saver

The server records the person who saved a trigger last: the last saver. You do
not send it. The server takes it from your sign-in.

The last saver must have a stored principal. A token of the bootstrap
administrator has no principal record, so a trigger that it saves would never
start. The server refuses that save with 403 and the code
`trigger.saver-denied`. Sign in as a person who has a principal record, or use
a token of such a person.

The server checks the last saver again at each start. A start needs that the
last saver still holds `unit:manage` and `unit:run-plan` on the stack or
workspace, and that the principal is not deleted or disabled. If the last saver
lost access, the server refuses the start with 403 and the code
`trigger.saver-denied`, and it writes an audit entry of the refusal. The
document of the trigger then has `needsNewSave: true`. A person who holds the
actions must save the trigger again, and so becomes its last saver. This holds
for a fire by hand too: a trigger that nobody maintains starts nothing.

A service classification rule can make the last saver a service principal. The
server then refuses the start in the same way, with 403 and
`trigger.saver-denied`. An account that a rule classified cannot save a trigger
either. Another person who holds the actions must save the trigger. A trigger that
runs as a service principal does not use the access of its last saver, so a
classification of the last saver does not stop it. If the server cannot read the
classification, it refuses the save or the start with `server.internal`. Each of
these refusals has a denied audit entry.

A job that waits is refused too. If a rule classified the person who started the
job, the job fails before its next phase, with the reason `the claim is refused:
the principal that started the job has a classification as a service principal`.
A phase that runs already goes on to its end.

The trigger keeps the ID of the principal record of its last saver, as well as
the subject. If a person leaves and a new person gets the same subject, the
new person is not the last saver. The server refuses the start with the same
code, and a person who holds the actions must save the trigger again.

## Before you start

Use an OpenTofu workspace in a namespace with one runner pool for jobs.
The example uses the namespace `acme`. Set `api` to the HTTPS address of
your server followed by `/api/dustpan/v1/namespaces/acme`. Set `unit_id`
to the stable ID of the workspace from the inventory API.

Work in a private directory outside the repository. Have your credential
manager write one `Authorization` header to `access.header` with mode `0600`.
Use the `Bearer` scheme and the access token of a person. Keep the token
out of command arguments and shell history.

## Save a trigger

This command saves a daily schedule. Set `trigger_id` to the `id` in the
response.

```sh
curl -q -fsS -H @access.header -d '{"kind":"schedule","frequency":{"preset":"daily"}}' "$api/units/$unit_id/triggers"
```

| Field | Content |
| --- | --- |
| `kind` | `follows`, `schedule` or `review-request-push` |
| `frequency` | For `schedule` only. Either `preset` (`hourly`, `every-6-hours`, `daily` or `weekly`) or `cron`, a custom expression of 5 fields in UTC. A custom expression cannot start a plan more than once an hour. |
| `source` | For `follows` only. `id`: the stable ID of the source, which must be in the same namespace. |
| `paths` | Optional, for `review-request-push` only. The paths in the repository that the trigger watches, 1 to 64 patterns (see "The paths of a push trigger"). |
| `runAsPrincipal` | Optional for `follows` and `schedule`. The stable ID of an enabled service principal in the same namespace. You must have permission to issue a token for it. |
| `enabled` | Optional. The default is `true`. A trigger that is off keeps its rule and starts nothing. |

A field that is not in the table fails the request with 400. A trigger belongs
to one unit and one kind. `PUT .../triggers/{trigger_id}` replaces the rule, and
it cannot move the trigger to another stack or workspace or change its kind.

If a trigger has a service principal, supply its ID or another permitted ID
on each replacement. The server checks your permission again. The selection
does not enable automatic starts. A manual fire uses your identity.

The answer is 201 with the trigger and a `Location` header. A trigger has an ID
that starts with `trg-`. A schedule answer has `frequency.expression`: the
cron expression, in UTC, that the schedule runs at. Read it to see the minute
and the hour of a preset.

See [Trigger limits](trigger-limits.md) for the number of triggers and followers you can save.

### The paths of a push trigger

A `review-request-push` trigger watches a set of paths in the repository. Set
them with `paths`:

```json
{"kind": "review-request-push", "paths": ["stacks/net", "modules/**/*.tf"]}
```

Each pattern is a path from the root of the repository. It matches the file with
that name, and each file below the directory with that name.

| Pattern | Matches |
| --- | --- |
| `stacks/net` | The file `stacks/net`, and each file below the directory `stacks/net` |
| `stacks/*/main.tf` | `stacks/net/main.tf`, not `stacks/net/a/main.tf`. `*` matches any characters in one part of the path. |
| `stacks/net?` | `stacks/net1` and each file below it. `?` matches one character. |
| `modules/**/*.tf` | `modules/a.tf` and `modules/net/a.tf`. `**` matches zero or more parts of the path. |
| `.` | Each file of the repository |

Upper case and lower case are different. The server refuses a pattern that is
absolute, empty, longer than 255 bytes or outside the repository, for example
`../other`. It also refuses a pattern that is not in its shortest form, for
example `a//b` or `a/`, a pattern that is in the list twice, a pattern with one
of the characters `[]{}!`, and a `**` that is not a whole part of the path. The
refusal is 400 with the code `trigger.invalid`, and the message names the
pattern.

Git lists a submodule or a symbolic link as one name. A change of that name
matters when it is a directory above a path, for example `modules` for the path
`modules/net`. The names after the first `*` or `?` of a pattern do not count.

If you send no `paths`, or an empty list, the trigger watches the working
directory of the code location of the stack or workspace. It follows a later
change of that directory. The answer always shows the paths that the trigger
watches, and `pathsOrigin` says where they come from:

| `pathsOrigin` | Source of `paths` |
| --- | --- |
| `trigger` | The trigger sets them. |
| `unit` | The directory in the settings of the stack or workspace. |
| `built-in-default` | No directory is set. The path is `.`, the root of the repository. |

The directory of a stack or workspace is a name and not a pattern. A `*` in it
matches only the character `*`. To keep the default on a replace, do not send
`paths`. If you send the directory back as `paths`, the server reads it as a
pattern of the trigger, and refuses it if it has a character that a pattern
cannot have.

## List the triggers

Check that `triggers` contains the ID you saved and that `enabled` is `true`.

```sh
curl -q -fsS -H @access.header "$api/units/$unit_id/triggers"
```

## A loop of units

A `follows` trigger that closes a loop is refused with 409 and the code
`trigger.cycle`. A loop is a chain of `follows` triggers that leads back to the
first stack or workspace, also across tools. The answer lists the units of the
loop in order, with the name that the tool of each unit uses. A stack or
workspace that you cannot read is not in the list: the message gives only the
number of such units. A trigger that is
off closes no loop. When you switch it on, the server checks it again.

## Delete a source stack

A saved `follows` trigger declares a dependency on its source. Switching the
trigger off keeps the dependency. To end the dependency, delete the trigger
or change its source.

If a stack has no managed resources but has followers, a normal stack delete
returns 409 with `trigger.dependents`. The message gives the count of distinct
follower stacks and workspaces. If you can read the source, the message can
include up to three follower names. You must have read access to each named
follower. The count includes a follower that is deleted but not yet purged. The
message does not name it. If the server cannot check the names or your access,
or if more than 5,000 stacks and workspaces follow the source, it gives only the
count and the command. Use `pulumi stack rm --force`
only if you intend to delete the stack despite its followers. The TFE-compatible
API treats a workspace DELETE request as a forced delete.

## Delete a trigger

Send `DELETE .../triggers/{trigger_id}`. The answer is 204. A stored trigger can
fail the checks of the server, for example after a restore of a backup that
another version made. The server does not serve such a trigger, and a read, a
replace or a fire of it fails. It starts no plan, and it takes no part in the
check for a loop of units. A delete deletes a trigger whose kind, frequency,
source, paths, enabled flag, last saver or last saver ID is not valid. The trigger must
still name the live unit of the path: a trigger whose unit ID or namespace does
not match the unit of the path, or whose ID is not valid, is not reachable
through this route. A delete needs `unit:manage` on the unit of the trigger.

## Fire a trigger

Use the repository, ref and directory of your workspace. This example starts
a plan even if the workspace has no stored code location.

```sh
curl -q -fsS -H @access.header -d '{"reason":"test run","location":{"repository":"acme/infra","ref":"main","directory":"net"}}' "$api/units/$unit_id/triggers/$trigger_id/fire"
```

If the workspace settings give the code location, you can omit `location`
or the entire body. The server then uses the stored location. If neither
the request nor the settings give a location, the fire fails with 422
`job.unsupported`.

| Field | Content |
| --- | --- |
| `reason` | Optional text for the audit entry. It has at most 200 characters and no control character. |
| `location` | Where the program and the config are in git: `repository` and `ref`, and optionally `connection`, `directory` and `revision`. This location takes precedence over the stored location. |

A fire starts one plan job as you. The job service checks your actions and
applies the gates, the approval rules, the freezes and the manual locks. The
answer is 201 with `job.id` and a `Location` header of the job. The job keeps
the source `api`, the trigger ID and the last saver of the trigger, and the
[jobs API](../reference/jobs-api.md) shows both in the field `trigger`.

To read the job, you need `namespace:read` on the namespace and `job:read`
on the workspace. Set `job_id` to `job.id` from the
response. Read the job and check that
`operation` is `plan` and that `trigger.id` matches `trigger_id`.

```sh
curl -q -fsS -H @access.header "$api/jobs/$job_id"
```

Send an `Idempotency-Key` header to make a retry safe. Two fires of one trigger
by one person with one key give the same job, also when they come in different
minutes. A second fire with that key and another reason or another location
fails with 409 and the code `trigger.fire-conflict`. The key has 1 to 255
printable ASCII characters. The answer to a second fire does not carry the
header `Idempotent-Replayed`. Another key starts another job.

Without a key, a double click starts one job: two fires of one trigger by one
person within the same minute give the same job. A double click that crosses a
minute boundary can start two jobs. Two people who fire one trigger in one
minute start two jobs.

| Status | Code | Meaning |
| --- | --- | --- |
| 409 | `trigger.disabled` | The trigger is off. |
| 403 | `trigger.saver-denied` | The last saver lost access, or a rule made the last saver a service principal. A person who holds the actions must save the trigger again. |
| 409 | `trigger.fire-conflict` | See above. |
| 409 | `job.frozen` | A change freeze of the namespace is active. |
| 409 | `runner.pool-required` | The namespace has no pool for jobs or the selected pool cannot run jobs there. |
| 422 | `job.unsupported` | The server cannot start the plan. Check that the request or the unit settings give a code location. |
| 429 | `job.limit` | The stack or workspace has too many open jobs. |

A manual lock on the unit does not make the fire fail. The job waits with the
wait reason `locked` until a person deletes the lock.

## The principal of a start

A start that no person makes acts as the run-as principal of its trigger, a
service principal that the person who saves the trigger selects. The server has
no built-in principal for such a start, and no rule in code gives a principal
an action: every action comes from a stored grant.

In this version, a start that no person makes does not reach the job service:

- A `follows` trigger can name its run-as principal, but the job service cannot
  check it yet, so an apply of the source starts no plan.
- A `schedule` trigger can name its run-as principal. The server still refuses
  each scheduled start, even with that selection.

Each such refusal writes a denied audit entry with the reason
`trigger.run-as-denied`. A fire by hand acts as the caller.

The subject prefix `system:namespace-service:` is reserved. The server refuses a
principal, a sign-in and a token with such a subject, and the check of an action
denies such a subject every action.

When a plan that you fire by hand reads the outputs of the source unit, the
grants of the caller and the grants of the last saver must both allow the read,
so a caller without access to the source gains none through a trigger. If the
last saver lost `unit:read` on the source, or if the principal of the last saver
is missing, deleted or disabled, the read fails. A plan that a trigger starts on
its own never uses the grants of the last saver. The server refuses each read of
another unit by such a plan. The guide
[Output sharing](output-sharing.md) says how a job reads an output of another
unit.

## Audit

Each save, replace and delete of a trigger writes an audit entry in the
namespace, with the action `unit:manage` and the trigger ID. Each start that the
check of the last saver refuses writes an entry with the outcome `denied`. The
audit entry of a start names the trigger and the last saver.
