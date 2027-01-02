# Approval defaults and approval rules

This guide shows how a namespace administrator turns on approval before apply
for a namespace, and how to store named approval rules. It shows the requests,
the roles that they need, and what the server does with the result today.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

Approval is off by default. A namespace with no approval default needs no
approval for any change.

## What the server does with these objects today

The routes below store, read and remove the objects. The server records each
write in the audit log of the namespace.

A job that changes something waits for approval when an approval default covers
it. A plan job changes nothing, so it needs no approval. A Pulumi update or an
OpenTofu run that a person starts with the CLI of the tool waits for no approval,
because the CLI cannot wait. A named approval rule has no effect until a gate
names it. Store the gate with the [gate configuration API](../reference/gate-config-api.md).

When the server has a job store, an approval default gives the phase that changes
something (apply, destroy, refresh or deliver) a gate. This rule holds for the
first version of that gate:

- The author of the job never counts as an approver of an approval default.
- The strictest default wins. A default of a collection or of a unit can raise
  the count of the namespace. It cannot lower it.
- A default that names no approvers lets any person who holds the approve action,
  and is not the author, approve in a console session.
- A default that names users or groups accepts a named user or an active
  member of a named group. The server checks the principal ID at approval.
  Reusing a name for a new account gives that account no right to approve
  an existing job. Save the default again to select the new account for
  future jobs.
- Each default is one requirement. If two defaults apply to one unit (for
  example, a default with 2 approvers of group `platform` in the namespace and a
  default with no approvers in a collection), the job gets one gate for each
  requirement. A unit has at most 3 requirements: one for the namespace, one for
  the collection and one for the unit. The gates have the names `default` (the
  defaults with no approvers, merged) and `default/<scope>` (a default that names
  users or groups).
- The approvers of all the gates of a job are distinct people. One person fills
  one place of one gate, also when that person is a member of the groups of two
  gates. In the example above, the job needs 3 people: 2 members of `platform`
  and 1 other person. The order of the approvals does not change the result.
- A job has no `unless` exemption. If any applicable default has an `unless`
  body, the job cannot start. Remove the body from that default.
- With `unitOwners`, each approval reads the nearest list of owners at the
  scope of the default or above it. A namespace default reads only the
  namespace. A collection default can inherit from its namespace. A unit
  default can also read the unit itself. A `principal:<ID>` owner names a
  principal by ID. A `group:<name>` owner names the current group. Free
  text grants no rights. Changes leave earlier approvals in place.
- Each gate keeps the `freshAuthSeconds` of its own requirement. See
  [Fresh windows on a job](#fresh-windows-on-a-job).
- A default with `freshAuthSeconds` 0 prevents the job from starting. The server
  cannot prove that a person used a step for one approval only. Give 60 to 900.
- If an older default names users without their IDs, check the names and save it
  again before starting.

In these cases, the start answers 503 with the code `gate.unavailable`. The
message names the requirement to change, even if it is the second requirement.

Before you use named users or unit owners, upgrade all servers that share the database.
An older development build can ignore these restrictions on a stored job and
let any holder of the approve action sign a gate that names only users or owners.
Do not start that build against the database while these jobs can run.

Before you use `freshAuthSeconds` on an approval default, upgrade all servers that
share the database. An older build does not read the window of a stored job.

## Fresh windows on a job

While the setting `freshAuthEnabled` is on, an approval fills a place of a gate
with `freshAuthSeconds` only when the last fresh step of the person is not older
than the window. The rules are:

- A step with a second factor, a passkey or an SSO sign-in meets a window. A
  password alone does not. The approval of a `destroy` still needs a second factor or
  a passkey.
- An access token gives no step. A machine fills only a gate that names it and
  has no window, also while the setting is off.
- A person whose step is too old for one gate can still fill a gate with a
  longer window, or with none. The approval then names only those gates in
  `for`. The person cannot approve the phase again, so sign in again first if
  the approval must count for the gate with the shorter window.
- When the step meets no gate of the approver, the server answers 403 with the
  code `mfa.fresh-step-required`. It stores no approval and writes a denial
  to the audit log. Sign in at `/api/server/sign-in/{provider}?fresh=1`, then approve again.
- The server compares the step with the time of the approval. A step that gets
  older later does not remove the approval.

The server checks the defaults again before it dispatches a queued job. If a
default then has a shorter window, the gate takes the shorter window. It never takes a
longer one, and it keeps its window when you remove the default. An approval that
does not meet the shorter window stops counting, and another person must approve. The
approval of a machine always stops counting when a gate gets a window, also while the
setting is off. A
job whose approvals still meet the shorter window waits until the next run of the
schedule, and then continues.

While the setting is off, the server asks for no step and stores none. If you turn
the setting on while a job waits, the earlier approvals of a gate with a window stop
counting. Other people must approve, or cancel the job and start it again.

The job document shows `freshAuthSeconds` and `freshAuthEnforced` for each gate.

## Let a machine approve

An approval with an access token is the approval of a machine. The token can belong
to a service principal or to a person. The server counts it only when a requirement
names the principal by its stable ID in `machineIds`. An entry in `users`, a
membership of a group, an ownership of the unit or a requirement that names no one
never admits a machine.

Name the machine in the default of the namespace. The ID is in the answer of
`GET /api/server/principals`:

```json
{"count": 1, "approvers": {"machineIds": ["prn-4kd9q2m7xw1ztr8bnhyc"]}}
```

The rules are:

- The machine also needs `namespace:read` on the namespace, and `job:read` and
  `job:approve` on the unit of the job. Without `namespace:read` or `job:read` the answer is 404.
- A requirement that names machines only accepts no person. To let a person approve too,
  name users, groups or the unit owners in the same requirement.
- To require a person in a session, set `approvers.humansOnly` to `true`.
  Even a token of a person in `machineIds` gets 403 for that requirement.
  Name a user, a group or the unit owners as well if you keep machine IDs.
  With only machine IDs, no one can approve. Another requirement of the same
  job can still accept a machine.
- A machine never approves a job that it started. No setting changes this.
- The server refuses to save a requirement with both `machineIds` and
  `freshAuthSeconds`, even when the window is 0 or `freshAuthEnabled` is off.
  Remove the window or give the machine its own requirement. A rule from a
  backup that has both fields accepts no machine approval.
- A job token, the trust token of a workload and an agent never approve.
- If you make a principal again with the same name, it has a new
  ID. Save the default again with the new ID.
- The server reads `machineIds` when the job starts. A later change of the default
  does not remove an ID from a job that waits. To stop the machine, disable the
  principal, or cancel the job.

If the ID does not name an enabled service principal or person, the save returns 422.
With `server:read-principals`, the code is `gate.approvers-machine-missing`.
Without that permission, the code is `gate.approvers-unmet`.

If no requirement accepts the machine, the server returns 403 and writes an entry
with the outcome `denied` to the audit log.

To see which machines a namespace names and whether it requires a person, read the default:

```sh
curl -H "Authorization: Bearer $DUSTPAN_TOKEN" \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/approval-default"
```

Do this for each collection and unit that has a default, too. The job document shows
`machineIds` for each gate, `humansOnly` when true and `machine` for each approval. The audit entry of an
approval has the changes `credential`, `machine` and `machineId`, and the ID of the token.

The starter of a job can issue a token to a different principal that approves
the job. The audit entry then shows `tokenCreatedByStarter` as `true`. A token
from another issuer gives `false`. When the server cannot compare the issuer
with the starter, it records `unknown`. This check never grants or refuses
an approval.

### Read the eligibility of each machine

When a rule or a default names machines, read `approvers.machineEligibility`.
On a job, read `machineEligibility` on each gate. The entries in `entries`
have the same order as `machineIds`. Each entry has `eligible` and a reason:

| Reason | What it means |
| --- | --- |
| `named` | The requirement accepts this machine. |
| `humans-only` | Only a person in a session can approve. |
| `fresh-window` | The stored requirement has a window. |
| `starter` | This principal started the job. |
| `destroy-step` | The destroy needs a fresh step. |
| `missing-id` | The stored ID is empty. |

`machinesAlone` is true when enough different machines can fill all the slots
of this requirement. The answer describes one requirement at a time. It does
not check current grants, token validity or whether another requirement uses
the same approval. The server checks the request when the machine approves.

### Best practices

Use these examples as the body of an [approval rule](#store-an-approval-rule).
Replace the ID and the group name with your own.

For a test unit, let a check approve the job with a service principal. Give
the check a different principal from the one that starts the job. Otherwise
the check cannot approve the job.

```json
{"count": 1, "approvers": {"machineIds": ["prn-4kd9q2m7xw1ztr8bnhyc"]}, "timeoutSeconds": 3600}
```

For a production unit, require a member of the platform group in a session.
A token alone cannot give this approval, even if its owner is in the group.

```json
{"count": 1, "approvers": {"groups": ["platform"], "humansOnly": true}, "timeoutSeconds": 86400}
```

If the job needs both approvals, use two requirements. A single requirement
with a count of two and both lists lets two members of the group approve
without the check.

## An apply that waits for the gates

When a runner job has a plan phase and an apply phase, the server asks the gates
of `change.planned` about the stored plan before the apply starts:

| Result of the gates | What the job does |
| --- | --- |
| `allow` | The apply starts after its approvals. |
| `warn` | The apply waits for a person who [starts it](../reference/jobs-api.md#start-an-apply-after-a-warn). The CLI has no command for that yet. |
| `awaiting-approval` | The apply waits, because this version cannot turn the approval of a gate into an approval of the job. Cancel the job. |
| `deny` | The job ends. |
| `error` | A gate or a fact gave no answer. The apply waits, and the server asks the gates again at the time `nextEvaluationAt` of the job. |

The server has no source for the input keys of a change yet, so
`context.change.available` is `false` and each key set is empty. A gate that
reads the keys uses its guard for unknown keys. A stored gate that fails the
current check, for example one saved with `context.change.paths`, counts as a
gate in error and the apply waits.

Use `deny` for a plan that must not run, `warn` for a plan that a person must look
at, and an approval default for a plan that other people must approve. The job shows
the wait `plan-gates` and the ID of the decision record. See
[the job document](../reference/jobs-api.md#phases).

## A plan whose state changed

An apply refuses a plan whose state changed after the plan. This holds for an
OpenTofu workspace and a Pulumi stack.

The server compares the state version that the plan read with the current
version of the unit. When the two versions differ, the job goes back to its plan
phase and plans again. The reason of the job names the state version that the
plan read and the current version. The new plan needs approval again.

## Set the approval default of a namespace

`PUT /api/dustpan/v1/namespaces/<namespace>/approval-default` sets the default.
While the setting `freshAuthEnabled` is on, the request must come from a console
session with a recent sign-in (see [Roles and actions](#roles-and-actions)). The body holds the count of approvals
and the approvers:

```json
{"count": 2, "approvers": {"groups": ["platform"]}}
```

The server answers 200 with the stored default:

```json
{
  "count": 2,
  "approvers": {"groups": ["platform"], "users": [], "unitOwners": false},
  "freshAuthSeconds": null,
  "version": 1
}
```

| Field | Meaning |
| --- | --- |
| `count` | The number of approvals. Give 1 to 10. |
| `approvers.groups`, `approvers.users` | Who may approve. To let any person who holds the approve action approve, give none, no `machineIds` and `unitOwners` false. Give at most 100 names of at most 256 bytes. |
| `approvers.humansOnly` | When true, only a person in a session can approve. An absent field means false. |
| `approvers.machineIds` | The stable IDs of the principals that may approve with an access token. Give at most 100 IDs. The answer omits an empty list. See [Let a machine approve](#let-a-machine-approve). |
| `approvers.unitOwners` | Lets the owners of the unit approve. |
| `freshAuthSeconds` | The age that a sign-in must not exceed for an approval. Give `null` for none, 0 for a new sign-in at each approval, or 60 to 900 seconds. |
| `version` | The version of the stored default. The server sets it. |

The body takes no other field. A body with an unknown field answers 400. A
value outside its bounds answers 422 with the field in the message.

The server refuses approvers that no one can meet, and answers 422 with the
reason in the message. This holds for an approval default and for an approval
rule:

- A group name must be a valid group name, and the group must exist. Make the
  group first. A group with no member counts no one.
- A user name must not hold a control character or start or end with white
  space. Use the subject of an existing, enabled person, service principal or
  workload. An agent cannot approve. The server looks up the subject when you
  save and stores its principal ID alongside the name. A person who has no
  principal yet must sign in before you can name them. Job approvals still
  require the group-based setup described above.
- When `unitOwners` is false, `count` must not be more than the number of
  people who can approve. The server counts each named user once and the
  enabled persons of each named group. A disabled principal does not count,
  and a member who left the group does not count. A person in two groups counts
  twice. A service principal or a workload in `users` or in a group counts no
  one. The server counts each ID in `machineIds` once unless `humansOnly` is
  true. Then it checks the IDs but counts only people who can approve in a
  session. With
  `unitOwners` true, or with no approver named, the server checks no count,
  because the owners or the holders of the approve action are not known when
  you save.

The groups belong to the installation, not to the namespace. The server
finds each group by its name when you save, and stores the ID of the group
with the name. The ID is the identity of the group: the name is a label. When someone renames a group, the rule shows the new name and
keeps the group as an approver. When someone removes a group, the rule keeps
the old name and the group counts no one. A new group with the same name has
another ID, so it does not become an approver of the rule. To make the new
group an approver, save the rule again with the name of the group.

With `server:read-principals`, an unknown or ineligible user returns 422 with
`gate.approvers-user-missing`. Without that permission, a missing user, a missing machine, a
missing group and a count above the number of eligible approvers all return
422 with `gate.approvers-unmet`. The answer omits names and membership counts.
Lower the count or ask an administrator to check the approvers.

`GET` on the same path reads the default. It answers 404 when the namespace sets
none. The answer has an `ETag` header with the version.

A `PUT` with no `If-Match` header replaces the stored default, or creates it. A
`PUT` with `If-Match: "<version>"` replaces that version only. If another
request changed the default, the server answers 409 and changes nothing. A `PUT`
with `If-None-Match: *` only creates the default. If one exists, the server
answers 412 with the code `gate.object-exists` and changes nothing.

`DELETE` on the same path removes the default and answers 204. It answers 204
also when the namespace sets no default. After that, the namespace needs no
approval again. `DELETE` also takes `If-Match`. A namespace that does not
exist answers 404 to each of these requests.

## Store an approval rule

An approval rule has an ID, the approvers, a count and a timeout. A gate names a
rule as `approval:<id>`.

`PUT /api/dustpan/v1/namespaces/<namespace>/approval-rules/<id>` stores a rule.
While the setting `freshAuthEnabled` is on, it needs a console session with a
recent sign-in. The body is:

```json
{"count": 2, "approvers": {"groups": ["platform"]}, "timeoutSeconds": 86400}
```

An access token can read a rule:

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/approval-rules/platform-review"
```

| Field | Meaning |
| --- | --- |
| `count` | The number of approvals. Give 1 to 10. |
| `approvers` | At least one group, user or `unitOwners`. |
| `authorMayApprove` | Lets the author approve. The default is `false`. |
| `freshAuthSeconds` | As for the default. |
| `timeoutSeconds` | The time that a change waits for approval. Give 3600 to 2592000. The default is 7 days. |

The ID in the path has 1 to 63 characters: lowercase letters, digits and `-`,
and it starts with a letter or a digit. The IDs `default` and `owners` are
reserved. The body must not hold an `id`.

- `GET .../approval-rules` lists the rules stored in this namespace, ordered by
  ID. It does not list rules of a wider scope. The answer is `{"rules":[...]}`.
  It answers 404 when the namespace does not exist.
- `GET .../approval-rules/<id>` reads one rule. It answers 404 for an unknown ID.
- `DELETE .../approval-rules/<id>` removes the rule and answers 204. If a stored
  gate names the rule, the server answers 422 and keeps the rule.

A namespace holds at most 64 approval rules. The 65th answers 422.

## Set an approval at a collection, a unit or the installation

The routes of the namespace have the same form at a collection and at a unit.
Put the scope in front of `approval-default` or `approval-rules`:

| Scope | Path prefix |
| --- | --- |
| A namespace | `/api/dustpan/v1/namespaces/<namespace>` |
| A collection | `/api/dustpan/v1/namespaces/<namespace>/collections/<collection>` |
| A stack or a workspace | `/api/dustpan/v1/namespaces/<namespace>/units/by-name/<tool>/<name>` |
| The installation | `/api/dustpan/v1` |

`<tool>` is `pulumi` or `opentofu`. Write the name of the unit with
percent-encoding: the stack `web/prod` is `web%2Fprod`. The default and the
rules of a unit stay with the unit, also after a rename. A new unit that has the
name of a removed unit starts with none.

The routes need the same actions, the same body, the same `If-Match` and `If-None-Match` rules and
the same sign-in as the routes of the namespace. The installation has approval
rules and no approval default. Its routes need `installation:read-gates` and
`installation:manage-gates` (see [Roles and actions](#roles-and-actions)).

A list shows the rules that are stored at its own scope. The list of a collection
does not show the rules of its namespace, and the list of the installation
does not show the rules of a namespace. A read of the ID of a rule that another
scope holds answers 404. A narrower scope cannot take the ID of a rule of a wider
scope: the server answers 409 with the code `gate.final`.

Set `SCOPE` to one of the prefixes, with the server URL in front. Sign in as the
page [Gate configuration API](../reference/gate-config-api.md#sign-in-for-a-change)
shows, so that `session.txt`, `CSRF` and `SERVER` are set. These calls set a rule
and a default at a collection, and read them:

```sh
SCOPE=$SERVER/api/dustpan/v1/namespaces/acme/collections/payments

curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"count":1,"approvers":{"groups":["platform"]}}' \
  "$SCOPE/approval-rules/platform-review"

curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"count":2,"approvers":{"groups":["platform"]}}' \
  "$SCOPE/approval-default"

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/approval-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -i -H @- "$SCOPE/approval-default"
```

A `DELETE` of `$SCOPE/approval-default` resets the scope to no default. It answers
204 also when the scope sets none. The [reference page](../reference/gate-config-api.md#calls-to-copy)
has one call for each scope and each kind of object.

When a change answers 409 with the code `gate.version-conflict`, another request
changed the object. Read the object again, as the last call above does for the
default. The header `ETag` holds the current version. Repeat the change with
`If-Match: "<version>"`.

With the setting `freshAuthEnabled` on, an access token never gives the recent
sign-in that a change needs. A change with a token answers 403 with the code
`mfa.fresh-step-required`. With the setting off, the change needs no recent
sign-in. Sign in to the console
again, and repeat the call with the session.

## Approve or reject a job that waits

A job that an approval default covers waits in the state `awaiting-approval`.
Each approver sends one request. The approver needs the action `job:approve` on
the stack or workspace of the job, and `job:read` to see the job. A rejection
by a person who did not start the job also needs `job:cancel` on the stack or
workspace of the job. The person who started the job can reject that job with
`job:approve` only.

First read the job. In its plan phase, take the `id` of the plan, the `sha256` of
the `plan-display` part, the `sha256` of the `plan-apply` part, and the
`stateVersion`. Then send the verdict with these values as the binding:

```text
POST /api/dustpan/v1/namespaces/acme/jobs/job-4kd9q2m7xw1ztr8bnhyc/approvals
{
  "verdict": "approve",
  "planBinding": {
    "plan": "pln-3fa7c1d0e9b24a68",
    "displaySha256": "5d41402abc4b2a76b9719d911017c592a0f1a5d0cc66a4fbb4a47ab1d53f1c8e",
    "applySha256": "7d793037a0760186574b0282f2f435e7b5e3b4d5a3c8c2a9f6c1e0d4b8a79f21",
    "stateVersion": "sv-17"
  },
  "comment": "The plan adds two subnets and changes nothing else."
}
```

The rules:

- A gate of two approvals needs two different people. A person who approves a
  second time gets 409 with the error code `job.already-approved`.
- A default that names groups lets only enabled members of those groups approve. A
  suspended membership gives no rights, so it does not count. The
  server compares the ID of the group, so a group that someone renamed still matches,
  and a group that someone made again with the same name does not. If the server
  cannot read the membership, it refuses the approval.
- The person who started the job cannot approve it, also when an agent started it
  for that person. That person can reject it with `job:approve` only.
- An agent cannot approve. An agent can reject as far as the person it acts for
  can reject.
- The binding must be the binding of the stored plan. If a new plan replaces the
  plan, the old approvals do not count, and the job waits again.
- The approval of a `destroy` job needs a fresh MFA step only when the setting
  `freshAuthEnabled` is on (see "The setting freshAuthEnabled"). With the setting
  on, sign in with a passkey. A missing
  or stale step gives 403 and `mfa.fresh-step-required`. A rejection needs
  no step.
- A person approves in a console session. An approval with an access token is
  the approval of a machine: see [Let a machine approve](#let-a-machine-approve).
- One `reject` ends the job in the state `rejected`. A rejection by a person who
  did not start the job needs `job:cancel` on the unit. A namespace
  administrator can add the grant after they check the grant list:

  ```sh
  printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
    "https://dustpan.example/api/server/namespaces/acme/grants"
  ```

  If the person holds `job:approve` but not `job:cancel`, the answer is 403 with
  the code `access.denied` and it names `job:cancel`.

When the last approval or confirmation arrives, the job goes to `queued`, and the server dispatches
the apply phase at once when no freeze, lock or other change holds the unit. If one of
them holds the unit, the server tries again each minute. If the state of
the unit changed after the plan, the dispatch refuses the approvals, and the job plans
again.

Before the dispatch of a phase that changes, the server reads the approval defaults
again. A default that adds a requirement moves the job back to `awaiting-approval`. A
default that you removed or lowered does not release a job. If the server cannot read
the defaults, the job stays `queued` with the wait reason `approval-defaults`, and the
audit log gets a denied entry for each check. Read the job to see the wait reason:

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/jobs/$JOB_ID"
```

The
[jobs API reference](../reference/jobs-api.md) lists the errors.

### The fresh fact of a console session

Each sign-in to the console sets two cookies. The session cookie
`__Host-dustpan_session` says who you are. The sealed access cookie
`__Host-dustpan_access` says how and when you last gave a fresh
authentication in this sign-in: its kind and its time. The access cookie lives
5 minutes. A request near its end gets a new one with the same kind and time.
A request never moves them.

| Sign-in | Kind | Time |
| --- | --- | --- |
| Passkey with user verification | `passkey` | The sign-in |
| Password and a second factor | `mfa` | The sign-in |
| Password alone, local or at a directory | `password` | The sign-in |
| SSO identity provider that gives the time of the authentication | `sso` | The time from the provider, when it is not in the future and not older than 15 minutes |
| SSO with no time from the provider, the dev sign-in, or the new session cookie after a change of a credential | none | none |

Read the fact of your session with `GET /api/server/session`: the fields
`freshKind` and `freshAt`. An empty kind and a null time are no fact.

To make a fresh step, sign in again: start the sign-in at the identity
provider with `/api/server/sign-in/{provider}?fresh=1`, or sign in again with
your passkey or your password. The new sign-in sets a new access cookie with a
new time.

The server reads the access cookie only after the session cookie
authenticated the request, and uses its fact only when the cookie belongs to
that session. An access cookie of another session or of another person, a
changed value, or an expired cookie gives no fact. The request itself still
works, with the refusals of a request with no fact.

### The setting freshAuthEnabled

The installation setting `freshAuthEnabled` turns the fresh step on and off for
the approval of a `destroy`, for the windows that `freshAuthSeconds` sets on
approval requirements, and for the changes that make a setting weaker. Its
default is `false`. A job confirmation still needs a fresh step. Read
the value and its source with `GET /api/dustpan/v1/settings`. The entry
`freshAuthEnabled` shows `value`, `default` and `source`. Change it with
`PATCH /api/dustpan/v1/settings`. The request needs three headers:

- `Content-Type: application/merge-patch+json`
- `If-Match` with the `ETag` that the `GET` returned
- `Idempotency-Key` with a new random value

The `ETag` already has its quotes, so send it as it is:

```sh
ETAG=$(printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sI -H @- "$SERVER/api/dustpan/v1/settings" \
  | tr -d '\r' | awk 'tolower($1) == "etag:" {print $2}')

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PATCH "$SERVER/api/dustpan/v1/settings" \
  -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H "If-Match: $ETAG" \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"freshAuthEnabled": true}'
```

The answer has the status 200, and the `GET` then shows `"source": "database"`.
To turn the setting off, send `{"freshAuthEnabled": false}`.

While the setting is off, no window applies. A job that waits only for a step in
a window then counts the approvals that it already has. If they meet each
requirement, the job goes to `queued` at the next check of the server, about one
minute later, and its phase can start. Before you turn the setting off, read the
jobs in the state `awaiting-approval`, and cancel each job that must not run.

On a server with a console sign-in, turning the setting off needs a console
session with a recent sign-in. An access token gets 403
`mfa.fresh-step-required`. The change writes one audit entry with the old and
the new value.

- `opendustpan dev` has a console sign-in. Its built-in sign-in method is the link
  that it prints with `--console-dir` on the first start of its directory, on a
  terminal. The link works one time, for 10 minutes. Sign in with it and send
  the change from that session. After a restart there is no link, and the
  server refuses the change to off. Turn the setting on in a dev directory only
  if you can start a new directory to turn it off again.
- A server has no console sign-in when it has no OIDC or LDAP provider and no
  `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a
  loopback address). Such a server cannot ask for a sign-in, so it refuses the
  change to off with 403 `mfa.fresh-step-required`, and the setting stays on.
  The refusal writes an audit entry, and the message names
  `--fresh-auth-enabled`. To turn the setting off, restart
  `opendustpan serve` with `--fresh-auth-enabled=false`.
- `--fresh-auth-enabled`, `DUSTPAN_FRESH_AUTH_ENABLED` and the key
  `freshAuthEnabled` of the configuration file lock the setting to on or to
  off. A read of the settings then shows `locked: true` and the source `flag`,
  `env` or `file`. A change of the setting to `true` or `false` through the
  API gets 409 `settings.locked`. `opendustpan dev` does not read them.

- With the setting off, an access token may approve a `destroy` when
  `machineIds` of the requirement names its principal and `humansOnly` is false. The server still checks
  the plan binding. The audit entry of a `destroy` approval records
  `auth: none`. An agent still cannot approve.
- With the setting on, each step in this guide asks for a fresh authentication,
  as the next section says.
- A change from on to off needs a fresh step, because it makes the installation
  weaker. A change from off to on needs none. Each change writes an audit entry
  with the old and the new value.
- A rule and an approval default keep their stored `freshAuthSeconds` while the
  setting is off. The rule API and the approval-default API show
  `"enforced": false` for each stored window that is not in force.
- The first-administrator code, the change or reset of a factor, the enrollment
  code and the break-glass proof ask as before, with the setting on or off.

### Destroy approval and the fresh step

With the setting `freshAuthEnabled` on, an access token, a job token, a trust
token or an agent cannot give the fresh step for a destroy approval. A break-glass session does not bypass this check.
The refusal changes no approval and writes an approval denial to the audit log.

With the setting on, the server checks the age of the step again before it
stores the signature. The installation window and each gate that the
approval fills must still allow the step. If an administrator shortens the
installation window during the request, the shorter window applies at the
write. A window of 0 does not accept a step from an earlier sign-in.

For a console session, the refusal holds the path of the sign-in that helps in the field `reauthenticate`. For
the approval of a destroy, it is the sign-in with a passkey, `/api/dustpan/v1/sign-in/passkey/begin`. For a job
confirmation, it is the sign-in at the identity provider of the session, for example
`/api/server/sign-in/corp?fresh=1`, when the provider uses OpenID Connect. For each other session, for example of
a local user, an LDAP provider or a plain OAuth 2.0 provider, it is the sign-in with a passkey.
A person with no factor must first open the factor enrollment page. The first
factor needs an email code, a key that the Git host lists, or an enrollment
code from an administrator. A session alone is not proof of an enrolled factor.

Use the same console session for the sign-in and the approval. Send both
cookies and the CSRF header. Omit the Authorization header. The server
uses the time of the step in the access cookie. A password alone or an SSO
sign-in alone cannot approve a destroy. The refusal starts with
“Destroy approval needs a fresh step.” Sign in with a passkey,
then check the plan again before you approve.

For a job confirmation, the requester can also use a recent SSO authentication.
A confirmation still needs a step when the setting is off. Only the original
requester can give either verdict. A rejection needs no fresh step.
The server refuses both verdicts if the requester ID is missing or if a new
account uses the same name. The audit entry of a successful step records `auth` and `authAt`. A window of zero currently
refuses all steps on these routes.

The composed plan and apply path is not available yet. The server starts plan
jobs only. It refuses the start of an apply and of a destroy with 422 and the
code `job.no-source`, because it cannot give the code of the job to a runner and
cannot check the claim on the resources yet.

## Roles and actions

| Step | Action | Object | Roles |
| --- | --- | --- | --- |
| Read a default or a rule | `namespace:read-gates` | The namespace | `viewer`, `secret-viewer`, `auditor`, `planner`, `writer`, `maintainer`, `admin`, `account-administrator`, `site-administrator` |
| Set or remove a default or a rule | `namespace:manage-gates` | The namespace | `admin`, `account-administrator`, `site-administrator` |
| Read a rule of the installation | `installation:read-gates` | The installation | `installation-operator`, `site-administrator` |
| Set or remove a rule of the installation | `installation:manage-gates` | The installation | `installation-operator`, `site-administrator` |

The actions of a namespace apply to the namespace of the path, also for a
collection or a unit of it. They give nothing on the installation: a holder of
`namespace:manage-gates` only gets 403 on a route of the installation, because a
rule of the installation acts on every namespace.

Only the `admin` role among the namespace roles can set or remove. A person
whom a rule gates can read that rule. A grant on another namespace gives nothing
here.

While the setting `freshAuthEnabled` is on, a change needs a console session with
a recent sign-in. If the sign-in is older than the freshness window of the
installation, the server answers 403 with the error code
`mfa.fresh-step-required` and the path of a new sign-in, and changes nothing. An
access token never gives a recent sign-in: a change with an access token answers
403 with the same code, changes nothing, and adds a failure entry to the audit
log. A read works with an access token.

## Errors

| Status | Cause |
| --- | --- |
| 400 | The body is not one JSON object, holds an unknown field, or is larger than 64 KiB. The error code is `request.body-invalid`. |
| 400 | The `If-Match` value is not one version in quotes, for example `abc` or `"0"`. The error code is `request.if-match-invalid`. |
| 400 | The `If-None-Match` value is not `*`, or the request has `If-Match` too. The error code is `request.if-none-match-invalid`. |
| 401 | The request has no valid credential. |
| 403 | The caller lacks the action on this namespace or on the installation. |
| 403 | `freshAuthEnabled` is on, and a change came with an access token or an old sign-in. |
| 404 | The namespace, the default or the rule does not exist. |
| 409 | The stored version changed, or (rule PUT) a wider scope holds a rule with this ID. |
| 412 | The `PUT` has `If-None-Match: *` and the default or the rule exists. The error code is `gate.object-exists`. |
| 422 | A field is outside its bounds, the ID is not valid, or a stored gate names the rule. The approvers cannot be met, for example a group that does not exist or a count above the people who can approve. |

## The audit log

Each set and each removal adds one entry of the kind `change` to the audit log of
the namespace. The entry holds the caller, the object (for example
`namespace/acme/approval-default`) and the version change. A read adds no entry.
See [Read the audit log](audit-log.md).
