# Gate configuration API

A gate says whether a change may go on. An access limit takes away an action that
a grant gives. An approval rule names the approvers and the count that a gate
asks for. An approval default sets the approval for each change of a scope. A
path set gives an ID to a group of file paths. An ownership rule names the people
who approve a change of some file paths. The
gate configuration API stores, reads, lists, replaces and deletes these objects.
The [guide to gates and access limits on state writes](../guides/state-write-gates.md)
explains what the server checks and what a refusal looks like. The
[guide to approval defaults and approval rules](../guides/approval-rules.md)
explains what the approval objects do.

## Paths

The paths of the API start with `/api/dustpan/v1`. Each path in this page is
relative to that prefix. A gate or an access limit has one scope: a namespace, a
collection of the namespace, a stack or workspace of the namespace, or the
installation. The scope is part of the path. `{scope}` stands for one of these
four prefixes:

- `/namespaces/{namespace}`
- `/namespaces/{namespace}/collections/{collection}`
- `/namespaces/{namespace}/units/by-name/{tool}/{name}`
- The installation: no prefix. The path of a route of the installation starts
  at the kind, for example `/gates/{id}`. See [The installation](#the-installation).

Write each variable segment with percent-encoding. `{tool}` is the code of the
tool: `pulumi` or `opentofu`. `{name}` is the name that the tool gives the unit.
The Pulumi stack `web/prod` of the namespace `acme` is
`/namespaces/acme/units/by-name/pulumi/web%2Fprod`. The server does not check
that the collection exists when it stores a gate.

The gates and the access limits of a stack or a workspace belong to the stack or
the workspace, not to its name. The server finds the stack or the workspace that
has the name now, and stores its stable ID. So:

- A rename of a Pulumi stack, a restore under a new name and a move to another
  collection keep the gates and the access limits of the stack or the workspace.
- A deleted stack or workspace keeps them until its final delete, which deletes
  them too. A restore gets them back. The routes of this page name a stack or a
  workspace by its name, so they do not reach the gates of a deleted one. The
  restore and the final delete of the deleted unit check them.
- A deleted unit's gates still count in the checks across scopes, for example a
  final gate of the namespace with the same ID, or the delete of an approval
  rule that one of them names. A refusal names such a gate by
  `deleted-unit/{tool}/{unitID}/{id}`, not by the name of the stack or the
  workspace, which a new one can have. The
  [deleted units](../guides/deleted-units.md) of the namespace list it by its
  tool and its `unitID`. Restore it to change its gates, or purge it to delete
  them.
- A new stack or workspace that has the name of a deleted one starts with none.
- A `PUT` for a name that no stack or workspace has now answers 404 with
  `unit.not-found`. A list for that name is empty, and a `GET` or a `DELETE` of
  one object answers 404 with `gate.not-found`.

The rows of this table hold for a namespace, a collection and a unit:

| Method and path | Action | Answer |
| --- | --- | --- |
| `GET {scope}/gates` | `namespace:read-gates` | The gates stored at the scope, ordered by ID |
| `GET {scope}/gates/{id}` | `namespace:read-gates` | One gate |
| `PUT {scope}/gates/{id}` | `namespace:manage-gates` | The stored gate |
| `DELETE {scope}/gates/{id}` | `namespace:manage-gates` | Status 204 |
| `GET {scope}/access-limits` | `namespace:read-gates` | The access limits stored at the scope, ordered by ID |
| `GET {scope}/access-limits/{id}` | `namespace:read-gates` | One access limit |
| `PUT {scope}/access-limits/{id}` | `namespace:manage-gates` | The stored access limit |
| `DELETE {scope}/access-limits/{id}` | `namespace:manage-gates` | Status 204 |
| `GET {scope}/approval-rules` | `namespace:read-gates` | The approval rules stored at the scope, ordered by ID |
| `GET {scope}/approval-rules/{id}` | `namespace:read-gates` | One approval rule |
| `PUT {scope}/approval-rules/{id}` | `namespace:manage-gates` | The stored approval rule |
| `DELETE {scope}/approval-rules/{id}` | `namespace:manage-gates` | Status 204 |
| `GET {scope}/approval-default` | `namespace:read-gates` | The approval default of the scope, or 404 when it sets none |
| `PUT {scope}/approval-default` | `namespace:manage-gates` | The stored approval default |
| `DELETE {scope}/approval-default` | `namespace:manage-gates` | Status 204, also when the scope sets none |
| `GET {scope}/path-sets` | `namespace:read-gates` | The path sets stored at the scope, ordered by ID |
| `GET {scope}/path-sets/{id}` | `namespace:read-gates` | One path set |
| `PUT {scope}/path-sets/{id}` | `namespace:manage-gates` | The stored path set |
| `DELETE {scope}/path-sets/{id}` | `namespace:manage-gates` | Status 204 |
| `GET {scope}/ownership-rules` | `namespace:read-gates` | One page of the ownership rules stored at the scope, ordered by ID |
| `GET {scope}/ownership-rules/{id}` | `namespace:read-gates` | One ownership rule |
| `PUT {scope}/ownership-rules/{id}` | `namespace:manage-gates` | The stored ownership rule |
| `DELETE {scope}/ownership-rules/{id}` | `namespace:manage-gates` | Status 204 |

Each action applies to the namespace of the path, also for a collection or a unit
of that namespace. A list shows the objects stored at its own scope. It does not
show the objects of a wider scope: the list of a collection does not show the
approval rules of its namespace. A `GET` of an ID that a wider scope holds
answers 404 with `gate.not-found`. The server serves these routes only when the
store keeps gates.

The list of ownership rules has pages. It takes `pageSize` and `pageToken`, each
one time. `pageSize` is a number from 1 to 256, and the default is 256. A scope
holds at most 256 ownership rules, so a request with no `pageSize` gets all of
them. The answer holds `nextPageToken`. Send it as `pageToken` to get the next
page of the same scope. It is empty on the last page. Any other query answers 400
with `request.invalid-query`. The other lists on this page have no pages and
answer each object.

A change (`PUT` or `DELETE`) works with a console session or an access token
while the installation setting
[`freshAuthEnabled`](../guides/approval-rules.md#the-setting-freshauthenabled)
is off, which is the default. While the setting is on, a change needs a console
session with a recent sign-in. An access token never gives one, so a change with
a token then fails with 403 and the code `mfa.fresh-step-required`. Sign in to
the console again and repeat the call with the session (see
[Sign in for a change](#sign-in-for-a-change)). The only exception is some changes
of an ownership rule (see
[the changes that an access token can make](#changes-that-an-access-token-can-make)).
A read works with a token. The server writes an audit entry for each successful
change.

## List starter packs

`GET /namespaces/{namespace}/gate-packs` needs `namespace:read-gates` on
the namespace. It lists the starter packs that ship with the server.
The list is the same for each namespace. The request makes no gate.

```json
{"packs":[{"id":"change-plan","version":1,"framework":"designed against SOC 2 CC8.1"}]}
```

The example gate in version 1 uses `evaluate` mode. It matches at
`change.planned` when the plan summary is unavailable for review.
The pack has no approval rule.

## The source of a change

At `change.planned`, `context.source.kind` says how the job started:

| Value | The job started from |
| --- | --- |
| `api` | A call of the API |
| `cli` | A command-line client. No runner job has this value. |
| `forge` | A push to a Git host |
| `self-service` | A self-service order |
| `agent` | An agent |
| `schedule` | A schedule |
| `trigger` | The change of another unit that this unit follows |

A condition on `schedule` does not cover `trigger`. A person and a service
token can both start a job through the API, so `api` alone cannot tell you
who started it. This condition matches starts from schedules, changes to
followed units, pushes and agents:

```cedar
["schedule", "trigger", "forge", "agent"].contains(context.source.kind)
```

## The counts of a plan

At `change.planned`, the group `context.plan` describes the stored plan that the
job applies:

| Fact | Meaning |
| --- | --- |
| `context.plan.available` | `true` when the server read the whole plan. When it is `false`, each count is 0 and says nothing about the plan. |
| `context.plan.add` | The resources that the plan creates |
| `context.plan.change` | The resources that the plan updates, imports, moves, or takes out of the state and keeps |
| `context.plan.replace` | The resources that the plan deletes and creates again. They are not in `destroy`. |
| `context.plan.destroy` | The resources that the plan deletes |
| `context.plan.resourceTypes` | The types of all these resources |

A plan can also change only outputs, or only record a drift of the resources. The
facts have no count for these. So a count of 0 everywhere does not mean that the plan
changes nothing.

To hold a plan that deletes something, and also a plan that the server cannot read,
use this condition:

```cedar
!context.plan.available || context.plan.destroy > 0 || context.plan.replace > 0
```

A condition such as `context.plan.available && context.plan.destroy > 0` does not match
a plan that the server cannot read. Use it only when such a plan may go on. The
answer of the save warns about it. When such a gate then lets an unknown plan go on,
the decision record has a `note` at the gate: `The gate did not check the plan,
because the server does not know these facts.` The job shows the same text under `unchecked`.

The plan is unknown when the runner stored no readable part (`plan-display`), when a
person redacted the plan, when the plan is larger than 64 MiB, or when it holds
something that the server does not know. It is also unknown when the server has no
key for the content of the plan.

The server tries again when the storage of the plans gives an error. After three
errors, or after one minute with no answer, the plan is unknown too. The warning in
the decision record then says that the plan storage did not answer. To try again,
start a new job.

For an unknown plan, the decision warns that the `plan` facts are not available. If
no gate decides against the plan, the apply waits for a person who
[starts it](jobs-api.md#start-an-apply-after-a-warn). The server has no source for
the input keys of a change yet, so `context.change.available` is `false` and the
key sets are empty.

The readable part of a Pulumi plan is the output of
`pulumi preview --json --show-sames --show-replacement-steps`. Without these flags,
the output leaves out some changes, and the server cannot see that they are missing.

The counts come from the readable part that the runner stored. The server cannot
compare that part with the plan file that the runner applies. So a gate on counts
trusts the runner.

## The input keys of a change

At `change.planned`, the group `context.change` describes the inputs that a
change edits:

| Fact | Meaning |
| --- | --- |
| `context.change.available` | `true` when the server knows the input keys. It is `false` for a runner job that applies a commit, and while no producer supplies the keys. |
| `context.change.inputKeys` | The keys of the inputs that the change edits |
| `context.change.secretKeys` | The keys of the secret inputs that the change edits |
| `context.change.truncatedKeys` | The keys emptied to fit the facts into 256 KiB |

When `context.change.available` is `false`, the three sets are empty, and an empty
set does not mean that no input changes. A clause that reads a key must guard the
read with `context.change.available` on the branch that evaluates it, or the save
fails with 422. This condition denies a change that edits `cidr`, and also a
change with unknown keys:

```text
!context.change.available || context.change.inputKeys.contains("cidr")
```

The opposite guard, `context.change.available && context.change.inputKeys.contains("cidr")`,
lets a change with unknown keys pass. The decision record and the answer of the
save show which branch the gate takes. A gate on `context.change.inputKeys` also
matches on `context.document.truncated.contains("change.inputKeys")` when the
server emptied that list.

A stored gate from an earlier build can fail the current check. The server
checks each stored gate against the current schema before it uses the gate, and
a gate that fails counts as a gate in error. The migration example in
[the Go SDK](sdk.md#gate-rules-and-schema-11) shows the rewrite and how to check
stored rules before an upgrade.

## Install a starter pack

`POST /namespaces/{namespace}/gate-packs/{id}/install` needs
`namespace:manage-gates` on the namespace. It takes no body. It adds the gate of
the pack to the namespace in `evaluate` mode, and a gate in that mode refuses
no change. The server evaluates gates at `change.planned` for the stored plan of a
runner job, before the apply. The decision record shows if the gate matched.
The server has no source for the input keys of a change yet, so the record
shows `context.change.available` false and empty key sets. A gate that requires
known keys does not match until a producer supplies them.

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  "$DUSTPAN_URL/api/dustpan/v1/namespaces/acme/gate-packs/change-plan/install"
```

The answer has status 201, the pack, and the stored gate:

```json
{
  "pack": {"id": "change-plan", "version": 1, "framework": "designed against SOC 2 CC8.1"},
  "gate": {"id": "require-plan", "decisionPoint": "change.planned", "mode": "evaluate", "version": 1}
}
```

The example shows some of the fields of the gate. An install works with an access
token and never asks for a recent sign-in, because it only adds a gate that
refuses no change. One effect stays: while the namespace has the gate, the installation
cannot save a `final` gate with the same ID. To change the gate to `enforce` mode, use
`PUT {scope}/gates/require-plan`.

| Status | Code | Reason |
| --- | --- | --- |
| 400 | `request.body-invalid` | The request has a body |
| 400 | `namespace.invalid-name` | The name of the namespace is not valid |
| 403 | `access.denied` | The caller does not have `namespace:manage-gates` on the namespace |
| 404 | `namespace.not-found` | The namespace does not exist |
| 404 | `gate.not-found` | The server ships no pack with this ID |
| 409 | `gate.version-conflict` | The namespace has a gate with the ID of the pack gate. The install changes nothing |
| 409 | `gate.final` | The installation has a `final` gate with the ID of the pack gate |
| 422 | `gate.limit` | The namespace has the maximum number of gates |
| 503 | `gate.unavailable` | The server cannot check the gate |

To install a pack again, or a later version of it, delete its gate first with
`DELETE {scope}/gates/{id}`. You then lose
your changes of the gate, and an `enforce` mode: the new gate starts in
`evaluate` mode.

The server writes one audit entry for each install. The entry names the caller
and the gate, and its reason names the pack and the version.

## The installation

The installation holds gates, access limits, approval rules, path sets and ownership rules. They act on every
namespace. A route of the installation has no scope prefix. The installation
holds no approval default, so no route of the installation has one.

| Method and path | Action | Answer |
| --- | --- | --- |
| `GET /gates`, `GET /access-limits`, `GET /approval-rules`, `GET /path-sets`, `GET /ownership-rules` | `installation:read-gates` | The objects stored at the installation, ordered by ID. The ownership rules come in pages |
| `GET /gates/{id}`, `GET /access-limits/{id}`, `GET /approval-rules/{id}`, `GET /path-sets/{id}`, `GET /ownership-rules/{id}` | `installation:read-gates` | One object |
| `PUT /gates/{id}`, `PUT /access-limits/{id}`, `PUT /approval-rules/{id}`, `PUT /path-sets/{id}`, `PUT /ownership-rules/{id}` | `installation:manage-gates` | The stored object |
| `DELETE /gates/{id}`, `DELETE /access-limits/{id}`, `DELETE /approval-rules/{id}`, `DELETE /path-sets/{id}`, `DELETE /ownership-rules/{id}` | `installation:manage-gates` | Status 204 |

Both actions apply to the installation object. The installation operator and the
site administrator hold them. A holder of `namespace:read-gates` or
`namespace:manage-gates` only gets 403 with `access.denied` on these routes, and
a token of a namespace gets the same answer. The list of the installation shows
the objects of the installation only. It shows no object of a namespace. The rules
of versions, IDs, bodies and fresh sign-in on this page hold for these routes too.

## Sign in for a change

While `freshAuthEnabled` is on, a change needs a console session, except
[some changes of an ownership rule](#changes-that-an-access-token-can-make). While it is
off, a change can use an access token as a read does. This example uses a local user with a password
([Local users with a password](../guides/local-users.md)). The person needs a role
that holds the action of the route, for example `admin` on the namespace or
`site-administrator`. A new installation has no person with a role: see
[Make the first administrator](../guides/first-administrator.md). `SERVER` is the
public URL of the server:

```sh
SERVER=https://dustpan.example

curl -c session.txt -X POST -H "Content-Type: application/json" \
  -d '{"userName":"alice","password":"<password>"}' \
  "$SERVER/api/dustpan/v1/sign-in/password"

CSRF=$(curl -s -b session.txt "$SERVER/api/server/session" | sed -n 's/.*"csrfToken":"\([^"]*\)".*/\1/p')
```

A change sends the cookie, the header `Origin` with the URL of the server and the
header `X-Dustpan-Csrf` with the CSRF value. A read sends an access token:

```sh
TOKEN=<access token>
```

## Calls to copy

Set `API` to the API of the server, and `SCOPE` to the scope of the object. Use
one of the `SCOPE` lines:

```sh
API=$SERVER/api/dustpan/v1

SCOPE=$API/namespaces/acme
SCOPE=$API/namespaces/acme/collections/payments
SCOPE=$API/namespaces/acme/units/by-name/pulumi/web%2Fprod
SCOPE=$API
```

Each call below has a read and a change. A change repeats the three headers. The
approval default has no installation row.

A gate:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/gates"
curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"decisionPoint":"state.write","condition":"context.operation.kind == \"unlock\"","outcome":"deny","message":"Unlocks are denied"}' \
  "$SCOPE/gates/no-unlock"
```

An access limit:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/access-limits"
curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"policy":"forbid (principal, action == OpenDustpan::Action::\"unit:write\", resource);"}' \
  "$SCOPE/access-limits/no-writes"
```

An approval rule. The group `platform` must exist, with at least one member (see
[Principals and groups](../guides/principals-and-groups.md)):

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/approval-rules"
curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"count":1,"approvers":{"groups":["platform"]}}' \
  "$SCOPE/approval-rules/platform-review"
```

An approval default, for a namespace, a collection or a unit:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/approval-default"
curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"count":1,"approvers":{"groups":["platform"]}}' \
  "$SCOPE/approval-default"
```

A path set. The first `PUT` makes it:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/path-sets"
curl -b session.txt -X PUT -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"globs":["modules/net/**"]}' \
  "$SCOPE/path-sets/network"
```

An ownership rule. The group `platform` must exist, with at least one member. The
first `PUT` makes the rule, and an access token can send it:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SCOPE/ownership-rules?pageSize=50"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PUT -H @- -H "Content-Type: application/json" \
  -d '{"count":1,"approvers":{"groups":["platform"]},"paths":["modules/net/**"]}' \
  "$SCOPE/ownership-rules/network"
```

To replace or delete a path set or an ownership rule, add the version that you read, for example
`-H 'If-Match: "1"'`.

To delete an object, send `-X DELETE` with the three headers and the path of the
object. To delete an approval default, send `-X DELETE` to `$SCOPE/approval-default`.
It answers 204 also when the scope sets none.

## IDs

An ID has 1 to 63 characters: lowercase letters, digits and `-`, and it does not
start with `-`. An ID that starts with `builtin/` is for a gate that only the
server makes. A request cannot name it. The IDs `default` and `owners` are not
valid for an approval rule. A scope holds at most 256 gates, 64 access limits,
64 approval rules, 64 path sets and 256 ownership rules.

## Versions

Each answer for one object has the field `version` and the header `ETag` with the
same value in quotes. A new object has version 1.

- A `PUT` with the header `If-Match` replaces that version only. If the stored
  version is another one, the answer is 409 with `gate.version-conflict`. A read
  of the object answers the current version in the `ETag` header. Read it, then
  repeat the change with that version.
- A `PUT` with the header `If-None-Match: *` only makes a new object. If the
  object exists, the answer is 412 with `gate.object-exists`, and nothing changes.
  The server checks this in the transaction of the write, so of two such requests
  at the same time only one makes the object.
- A `PUT` with neither header replaces the stored object, or makes it. For a path
  set and an ownership rule, it only makes a new object. A `PUT` with both
  headers, or with another value of `If-None-Match`, answers 400.
- A `DELETE` with `If-Match` deletes that version only. Without it, the
  `DELETE` deletes the stored version. For an object that does not exist, the
  answer is 404.
- A replace and a delete of a path set or of an ownership rule need `If-Match`.
  Without it, the answer is 428 with `request.precondition-required`, and the
  object does not change. A `PUT` with `If-Match: "0"` also makes a new object,
  and answers 409 for one that exists.

## Idempotency-Key

Each `PUT` and `DELETE` on this page, and the install of a starter pack, take the
optional header `Idempotency-Key`. A client that sends a call again after a
time-out sends the same key and the same request. The key has 1 to 255 printable
ASCII characters. The server keeps the answer of a key for 24 hours.

- The first request runs. The server stores its answer in the same transaction
  as the change and its audit entry.
- A second request with the same key and the same request changes nothing. It
  gets the first answer, with the header `Idempotent-Replayed: true`.
- Where a write needs a fresh sign-in, a second request needs one too. The
  exception is an ownership rule: its second request needs none.
- A second request for a [break-glass pass](../guides/gate-break-glass.md#get-a-pass)
  never gets the pass again. It answers 409 with
  `request.idempotency-key-replayed-secret`.
- The server checks the action of the caller again before it sends a stored
  answer. A caller who lost the action gets 403.
- The body, the query, the `If-Match` header and the `If-None-Match` header are
  part of the request. The same key with another one of them gets 422 with
  `request.idempotency-key-reused`.
- A key belongs to one caller, one method and one path.
- A key belongs to one collection, stack or workspace too. When you delete the
  object and make a new one with the same name, the key of a request on the old
  object gets 422 with `request.idempotency-key-reused`. Send a new key. While
  no object has the name, the key gets the first answer. The key of a request on
  a collection that did not exist also gets 422 after you make the collection.
- When a new object takes the name while the first request runs, the request
  gets 404 and changes nothing. The code is `collection.not-found` or
  `unit.not-found`.
- A refused call stores no answer, so the key stays free. The exception is a
  call that gets 428: the server stores that answer. Send a new key with the
  `If-Match` header.
- A replay adds no entry to the audit log. The first request added it.

## The gate document

A request body is one JSON object of at most 64 KiB. A field that is not in the
list fails the request with 400. The body names no `id` and no scope: the path
names both.

| Field | Content |
| --- | --- |
| `decisionPoint` | The point where the gate runs: `change.propose`, `change.planned`, `change.apply`, `profile.save`, `profile.open` or `state.write` |
| `condition` | The body of the `when` clause, a Cedar expression over the facts of the decision point. Name each fact with the `context.` prefix, for example `context.unit.tool`. An empty value means true. At most 4 KiB. |
| `unless` | The body of the optional `unless` clause. At most 4 KiB. |
| `outcome` | `deny`, `warn` or `approval:<rule ID>` |
| `message` | The text that a refusal shows. It can name a fact as `{{unit.tool}}`. At most 1 KiB. A gate needs a message. |
| `mode` | `enforce` or `evaluate`. An empty value means `evaluate`: the match goes in the decision record and has no effect. |
| `onError` | `fail` or `skip`. An empty value means `fail`. With `skip`, an error of the gate, or a policy engine that does not answer, counts as no match. |
| `final` | `true` stops a narrower scope from shadowing the gate or passing it with a break-glass |
| `reason` | A request only. The reason of a change that makes a final gate weaker. At most 1 KiB, in one line. |
| `acceptHeldLocks` | A request only. `true` saves a gate at `state.write` while tools hold locks on stacks or workspaces in its scope. See [Held locks](#held-locks). |

An answer also holds `id`, `version`, and `checkedWith`: the `engine` and the
`schema` that the gate passed when the server saved it. An answer shows the
effective `mode` and `onError`, also when the request left them empty.

The answer of a save can hold `warnings`. The server stored the gate, but a change
passes it while the server does not know some facts, for example the plan. Each
warning names the flag, such as `context.plan.available`. Only a gate that denies or
needs an approval gives this warning. Do not send `warnings` in a request.

The server checks the condition and the `unless` clause against the fact schema
of the decision point before it stores the gate. A gate that does not parse, that
names an unknown fact, or that has a type error fails with 422. A gate at
`change.propose`, `change.planned` or `change.apply` can read a path set (see
[A gate that reads a path set](#a-gate-that-reads-a-path-set)).

Write the name of a fact or a group directly after `context`, for example
`context.plan.available`. The server refuses a clause that uses `context` alone,
for example in an `if`, a record, a set or a comparison, also inside a negation
or a short-circuit branch. Such a clause can hide which fact it reads. An unknown
count then has the value 0 and looks like a known count. The server also refuses
`context.paths` with no field directly after it. The same rules apply to the
`if` of an ownership rule and to each access limit.

A clause that reads a field of a group with `available` must guard the read with
that flag on the branch that evaluates it. The check follows negation, the
short-circuit branches of `&&` and `||`, and `if`. A flag in the other branch or
in the other clause does not count. An unavailable value cannot make a negative
membership condition pass: the save refuses `!context.change.inputKeys.contains("cidr")`.
Use `context.change.available && !context.change.inputKeys.contains("cidr")` to
match only known keys, and
`!context.change.available || !context.change.inputKeys.contains("cidr")` to
match unknown keys explicitly as a fail-closed deny or approval gate. The
migration example is in [the Go SDK](sdk.md#gate-rules-and-schema-11).

A stored gate can fail a check that a later version of the server added. The server
does not delete or change that gate. Each evaluation of the gate gives an error, and
the decision record names the gate and the reason:

- With `mode` `enforce` and `onError` `fail`, the server refuses the change.
- With `onError` `skip`, the gate counts as no match, and the change can go on. At
  `state.write`, the server refuses the write when the read of the state also
  fails.
- With `mode` `evaluate`, the error has no effect on the change.

To fix the gate, save it again with a clause that the server accepts. A `final` gate
needs a `reason` for that. A `GET` does not show that a stored gate fails the check:
the field `checkedWith` names the check at the last save.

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
with the scope of the gate, which is part of the path of the request. The rest of
the message is the same at each scope:

- A namespace gate, `PUT /namespaces/acme/gates/x`: `namespace/acme/x`.
- A collection gate, `PUT /namespaces/acme/collections/payments/gates/x`: `collection/acme/payments/x`.
- A unit gate, `PUT /namespaces/acme/units/by-name/pulumi/web%2Fprod/gates/x`: `unit/acme/pulumi/web%2Fprod/x`.

A change that makes a final gate weaker needs a `reason`. A change is weaker when
it switches the mode to `evaluate`, clears `final`, or changes the decision
point, the condition, `unless`, the outcome or `onError`. Without a reason, the
change fails with 409. Delete a final gate with the query parameter `reason`, for
example `DELETE .../gates/hold?reason=freeze%20ended`. The server writes the
reason in the audit entry.

A final gate of a wider scope stops a gate of a narrower scope with the same ID.
A gate with the outcome `approval:<rule ID>` needs the approval rule at its scope
or at a wider scope. The server refuses the delete of an approval rule that a
stored gate names.

### Held locks

A gate at `state.write` runs when a tool takes a lock. A lock that a tool holds
now was taken under the gates of that time. A new gate does not change it: the
holder can write state under the lock until it ends. The new gate applies at
the next lock.

For a Pulumi update, the gate runs when the CLI creates the update. The update
holds the lock from its start to its end. An update that a client created before
the save, and did not start, holds no lock, so the save does not list it. Such an
update can still start and write state.

The save of a gate at `state.write` that compares `context.operation.kind` with
`import` is refused, because no write has that kind there. `pulumi import` has the
kind `apply`.

The save of a gate at `state.write` checks the tool locks that are held on
the stacks and workspaces in its scope. When a lock is held, the save answers
409 with the code `gate.held-locks` and stores nothing. The field `heldLocks` of
the answer lists each lock: the unit (`unitID`, `tool`, `namespace`, `name`),
the `holder` and the time `since`. Repeat the save with `"acceptHeldLocks": true`
to save the gate. The audit entry of the save names each held lock. One
save accepts at most 1000 held locks. With more, the save answers 422 with the
code `gate.limit` and stores nothing. A manual lock does not count: it does not pass the gates.

```json
{
  "message": "1 lock is held on units in the scope of the gate. A held lock is not changed by the gate. Send acceptHeldLocks true to save the gate",
  "code": 409,
  "errorCode": "gate.held-locks",
  "heldLocks": [
    {"unitID": "ws-...", "tool": "opentofu", "namespace": "acme", "name": "net", "holder": "alice", "since": "2026-12-18T09:00:00Z"}
  ]
}
```

A gate at another decision point does not meet a held lock, so its save checks
no lock.

## The access limit document

| Field | Content |
| --- | --- |
| `policy` | One Cedar `forbid` policy over the principal, the action and the resource. At most 4 KiB. |

An answer also holds `id` and `version`. The policy must have the effect
`forbid`. A policy with the effect `permit` fails with 422. A policy that names
an action that the server does not know also fails with 422. So does a policy
that uses `context` as a whole value, including inside a negation or a
short-circuit branch. A policy that
leaves no person who can manage the gates of the scope also fails with 422: see
[A limit must leave a person who can delete it](../guides/state-write-gates.md#a-limit-must-leave-a-person-who-can-delete-it).

A policy can name one stack or workspace as the resource, for example
`OpenDustpan::Object::"pulumi:acme/web/prod"`. The server compares the current
name, also for a job that started before a rename. After a rename, the policy does
not follow the stack to its new name. To keep a limit on a stack after a rename,
save it at the scope of the stack.

## The path set document

A path set gives an ID to a group of file paths, for example `network` for the
files of the network module. A gate reads the path set by its ID. The server
stores path sets and the gates that read them. It evaluates gates at
`change.planned` for the stored plan of a job. For a change with no list of
paths, `context.paths.available` is `false` and the path facts have no value.

| Field | Content |
| --- | --- |
| `globs` | 1 to 64 globs, with at most 8 KiB in total. A path is in the set when it matches one or more globs. |
| `reason` | A request only. The reason of a change of a path set that a final gate reads. At most 1 KiB, in one line. For a delete, use the query parameter `reason`. |

An answer also holds `id` and `version`. A glob is a path from the root of the
repository, with `/` between its segments:

| Text in a glob | Meaning |
| --- | --- |
| `*` | Any number of characters in one segment, also none |
| `?` | One character in one segment |
| `**` as a whole segment | Any number of whole segments, also none |
| Any other character | The same character |

The server refuses these globs with 422 and `gate.invalid`. The message names the
position of the glob, for example `globs[0]`:

- An empty glob, and the same glob two times.
- A glob that starts or ends with `/`, or that holds `//`.
- A glob with a segment `.` or `..`.
- A glob with `**` next to other characters, for example `**.tf`. Write
  `**/*.tf`.
- A glob with one of the characters `\ [ ] { } !`, or with a hidden character.
  A hidden character is, for example, a control character, a soft hyphen or a
  zero-width joiner. A path set has no negation.

Write `?` to match one of `[ ] { } !` in a path.

Unicode can write one letter in two ways, for example `é` as one character or as
`e` with an accent. The server compares the characters and does not change them.
Copy the path from the repository, so that the glob has the same form.

A letter of a glob matches the same letter only: `Docs` does not match `docs`. A
glob matches the whole path, not a part of it:

| Glob | Path | Match |
| --- | --- | --- |
| `modules/net/**` | `modules/net/main.tf` | yes |
| `modules/net/**` | `modules/net/rules/dns.tf` | yes |
| `modules/net/**` | `modules/network/main.tf` | no |
| `modules/net/**` | `old/modules/net/main.tf` | no |
| `modules/net/**` | `modules/net` | yes |
| `modules/net` | `modules/net/main.tf` | no |
| `modules/net/*` | `modules/net/main.tf` | yes |
| `modules/net/*` | `modules/net/rules/dns.tf` | no |
| `*.md` | `README.md` | yes |
| `*.md` | `docs/a.md` | no |
| `**/*.md` | `docs/a.md` | yes |
| `**/*.md` | `README.md` | yes |
| `modules/**/*.tf` | `modules/main.tf` | yes |
| `modules/**/*.tf` | `modules/net/rules/dns.tf` | yes |
| `modules/**/*.tf` | `modules/net/README.md` | no |
| `**/net/**` | `live/net/prod/main.tf` | yes |
| `env-?.yaml` | `env-1.yaml` | yes |
| `env-?.yaml` | `env-10.yaml` | no |
| `.github/**` | `.github/workflows/ci.yaml` | yes |
| `*` | `.gitignore` | yes |
| `**` | `modules/net/main.tf` | yes |
| `Docs/**` | `docs/a.md` | no |

### A gate that reads a path set

A gate reads three facts for each path set:

| Fact | True when |
| --- | --- |
| `context.paths.changed` | The changed paths, as relative paths |
| `context.paths.touches["<ID>"]` | One or more changed paths are in the path set |
| `context.paths.only["<ID>"]` | One or more paths changed, and each changed path is in the path set |

`context.paths.available` is false when the server does not know all the changed
paths:

- The change has no list of paths, for example a write from a CLI.
- The list is not complete, has more than 4096 paths, or holds more than 1 MiB.
- A path is not a clean relative path, for example a path with `..`, a backslash
  or a hidden character.

The three facts then have no value. A clause that reads one of them must guard
the read with `context.paths.available` on the branch that evaluates it, or the
save fails with 422. This gate asks for an approval when a change touches the
network module, or when the server does not know the paths:

```json
{
  "decisionPoint": "change.planned",
  "condition": "!context.paths.available || context.paths.touches[\"network\"]",
  "outcome": "approval:platform-review",
  "message": "A change of the network module needs an approval"
}
```

Write the ID of the path set as plain text in the condition, as in the example. A
gate can read a path set of its own scope or of a wider scope. The server refuses
another ID with 422, and the message names the ID. A gate reads at most 64 path
sets.

The server refuses the delete of a path set that a gate reads. The message names
the gate. A change or a delete of a path set that a final gate reads needs a
`reason`: the server answers 409 with `gate.final` without one. Send the reason of
a delete in the query parameter `reason`.

A gate reads `context.paths.changed` for the paths themselves. The fact document
has a limit of 256 KiB. Above it, the server empties the largest lists and keeps
`context.paths.available` true. It writes the name of each emptied list in
`context.document.truncated`. A gate that denies on `context.paths.changed` must
also match on `context.document.truncated.contains("paths.changed")`.

### Scopes of a path set

A narrower scope cannot use the ID of a path set of a wider scope, and a wider
scope cannot use the ID of a path set of a narrower scope. The answer is 422 with
`gate.invalid`, and the message names the other scope.

## The ownership rule document

An ownership rule names the people who approve a change of some file paths. The
server stores ownership rules. It does not evaluate them yet, so a rule asks for
no approval today.

| Field | Content |
| --- | --- |
| `mode` | `evaluate` or `enforce`. A new rule with no `mode` is in `evaluate` mode. |
| `paths` | At most 64 globs, with the grammar of [the path set document](#the-path-set-document). No glob means each path. |
| `when` | At most 20 entries, in order. Each entry has `if` and `result`. `if` is a condition over the facts of `change.planned`, with at most 4 KiB. The `result` `auto` asks for no approval of this rule, and `never` asks for one. The first entry that matches gives the result. |
| `approvers` | One or more names in `groups` or `users`. An ownership rule cannot use `unitOwners`. |
| `count` | The number of approvals, 1 to 10 |
| `freshAuthSeconds` | How recent the sign-in of an approver must be: `0`, or 60 to 900 seconds. `null` asks for no recent sign-in. |

An answer also holds `id`, `version` and `enforced`. The value of `enforced` is
false when `freshAuthSeconds` is `null` or when the installation setting
`freshAuthEnabled` is off. The body holds at
most 64 KiB.

This rule asks for two approvals of the group `platform` for a change of the
network module. A scheduled run that destroys nothing needs none:

```json
{
  "mode": "evaluate",
  "paths": ["modules/net/**"],
  "when": [
    {"if": "!context.plan.available || context.plan.destroy > 0", "result": "never"},
    {"if": "context.source.kind == \"schedule\"", "result": "auto"}
  ],
  "approvers": {"groups": ["platform"]},
  "count": 2
}
```

The server refuses an entry that is not valid with 422 and `gate.invalid`. The
message names the position of the entry, for example `when[0]`. A condition can
read a path set of the scope or of a wider scope, as a gate does.

A narrower scope cannot use the ID of an ownership rule of a wider scope, and a
wider scope cannot use the ID of a rule of a narrower scope. The answer is 422
with `gate.invalid`, and the message names the other scope.

### Changes that an access token can make

With `freshAuthEnabled` on, these writes need a console session with a recent
sign-in. An access token gets 403 with `mfa.fresh-step-required`:

- Each delete.
- Each change of a rule that is in `enforce` mode before or after the change, also
  a change that makes the rule stricter.
- A write that adds or changes an `auto` entry. A change of the entries before an
  `auto` entry changes that entry too, because it can then match other changes.
- A change that lowers `count`, that makes `freshAuthSeconds` longer or `null`,
  or that changes `paths` or `approvers`. The server does not compute which
  list of paths or approvers is stricter, so it asks for a sign-in for each change
  of them.

An access token can make each other write, for example a new rule with no `auto`
entry, a higher `count` in `evaluate` mode or a new `never` entry at the end.

An access token can also make a new rule in `enforce` mode. When the server
evaluates ownership rules, such a rule can block each merge of the stacks and
workspaces that it covers. Give `namespace:manage-gates` only to the automation
that must have it.

## Audit entries

Each successful change at a namespace, a collection or a unit writes one audit
entry of the kind `change` in the audit log of the namespace. The entry holds the subject, the object, the old and the
new version, and the reason of the request, if it has one.

| Change | Action in the entry |
| --- | --- |
| A set of a gate | `namespace:set-gate` |
| A delete of a gate | `namespace:delete-gate` |
| A set of an access limit | `namespace:set-access-limit` |
| A delete of an access limit | `namespace:delete-access-limit` |
| A set of an approval rule | `namespace:set-approval-rule` |
| A delete of an approval rule | `namespace:delete-approval-rule` |
| A set of an approval default | `namespace:set-approval-default` |
| A delete of an approval default | `namespace:delete-approval-default` |
| A set of a path set | `namespace:set-path-set` |
| A delete of a path set | `namespace:delete-path-set` |
| A set of an ownership rule | `namespace:set-ownership-rule` |
| A delete of an ownership rule | `namespace:delete-ownership-rule` |

A change at the installation writes its entry in the audit log of the installation
(`@server`), with the action `installation:set-gate`, `installation:delete-gate`,
`installation:set-access-limit`, `installation:delete-access-limit`,
`installation:set-approval-rule`, `installation:delete-approval-rule`,
`installation:set-path-set`, `installation:delete-path-set`,
`installation:set-ownership-rule` or `installation:delete-ownership-rule`. The entry
names the caller. The object of the entry is the scope key of the object, for
example `installation/gates/no-unlock`.

When a set changes the mode of a gate, the entry also holds the old and the new
mode, as the change `gate/<id>.mode`.

When a set of an ownership rule adds or changes an `auto` entry, the entry in the
audit log holds the condition, as the change
`ownership-rule/<id>.when[<position>].auto`. For a changed entry, it holds the old
condition too. When a set changes the mode of an ownership rule, the entry holds the
old and the new mode, as the change `ownership-rule/<id>.mode`.

A refused write of an ownership rule has the outcome `denied`, or `failure` when
the answer is a 5xx status. When the caller does not have the action, the reason
names the method and the route. When the caller has the action, the reason starts
with the error code. It also holds the scope and the ID of the rule, for example
`namespace/acme/net`, and, for a rule that is not valid, the cause.

## Errors

Each answer holds the field `errorCode`.

| Status | `errorCode` | Cause | The command that helps |
| --- | --- | --- | --- |
| 400 | `request.body-invalid` | The body is not one JSON object, has a field that is not in the list, or names an `id` or a scope | Send no `id` and no `scope`. See [the gate document](#the-gate-document), [the access limit document](#the-access-limit-document), [the path set document](#the-path-set-document) or [the ownership rule document](#the-ownership-rule-document) |
| 400 | `request.invalid-object` | The collection name, the tool or the unit name in the path is not valid | Check the name with `GET $SERVER/api/dustpan/v1/namespaces/acme/collections` |
| 400 | `request.if-match-invalid` | The `If-Match` header is not one version in quotes | Send `-H 'If-Match: "1"'` |
| 400 | `request.if-none-match-invalid` | The `If-None-Match` header is not `*`, or the request has an `If-Match` header too | Send `-H 'If-None-Match: *'` to only make an object, or `-H 'If-Match: "1"'` to replace one |
| 400 | `request.invalid-query` | A query parameter of the list of ownership rules is not valid | Send the request again without `pageToken`, with a `pageSize` from 1 to 256 |
| 400 | `request.idempotency-key-invalid` | The `Idempotency-Key` header is not one valid key | Send one key of 1 to 255 printable ASCII characters |
| 400 | `request.idempotency-key-unavailable` | The server keeps no `Idempotency-Key` records | Send the request without the header |
| 403 | `access.denied` | The caller lacks the action. A holder of a namespace action only gets this answer on a route of the installation. | List the grants of the caller with `GET $SERVER/api/dustpan/v1/me/grants` |
| 403 | `mfa.fresh-step-required` | The setting `freshAuthEnabled` is on, and the change has no recent sign-in or uses an access token. For an ownership rule, see [the changes that an access token can make](#changes-that-an-access-token-can-make). | Sign in again, then repeat the call with the session (see [Sign in for a change](#sign-in-for-a-change)) |
| 404 | `gate.not-found` | The object does not exist at the scope, or another scope holds it | List the scope with `GET $SCOPE/approval-rules` |
| 404 | `collection.not-found` | The collection was deleted while a request with an `Idempotency-Key` ran | Read the collection again, then repeat the call |
| 404 | `unit.not-found` | A `PUT` names a stack or a workspace that does not exist now, or a deleted one | Make the stack or the workspace first, then repeat the call |
| 409 | `gate.version-conflict` | The stored version is not the version of `If-Match`. For an access limit: also when another limit of the installation or of the namespace changed during the save. | Read the version with `GET $SCOPE/approval-default`, then repeat the change with `If-Match` |
| 409 | `gate.held-locks` | A gate at `state.write`, and tools hold locks on stacks or workspaces in its scope. The answer lists each lock. The server stores nothing. | Repeat the call with `"acceptHeldLocks": true` in the body (see [Held locks](#held-locks)) |
| 409 | `gate.final` | A final gate forbids the change, or the change needs a reason. For an approval rule: a wider scope holds a rule with the same ID. | List the rules of the wider scope with `GET $SERVER/api/dustpan/v1/namespaces/acme/approval-rules`, then choose another ID |
| 412 | `gate.object-exists` | The `PUT` has `If-None-Match: *` and the object exists | Read the object with `GET $SCOPE/approval-rules`, then choose another ID or replace it with `If-Match` |
| 409 | `request.idempotency-key-in-progress` | The first request with this `Idempotency-Key` has not ended | Send the same request again later |
| 409 | `request.idempotency-key-lost` | A newer request took the `Idempotency-Key` before this request ended. The server stores nothing. | Send the same request again later |
| 422 | `request.idempotency-key-reused` | The `Idempotency-Key` was used with another request | Send a new key for a new request |
| 428 | `request.precondition-required` | A replace or a delete of a path set or of an ownership rule has no `If-Match` header | Read the version with `GET $SCOPE/path-sets/network`, then repeat the change with `If-Match` |
| 422 | `gate.invalid` | A field is not valid, an ID is not valid, or the engine refuses the policy. The message names the first problem. | Fix the field that the message names, then repeat the call |
| 422 | `gate.limit` | A condition, an `unless` clause or a policy is over 4 KiB. The globs of a path set, or the `paths` of an ownership rule, are over 8 KiB. The scope holds the most objects of the kind. For approval rules and path sets the most is 64, and for ownership rules it is 256. | List the scope with `GET $SCOPE/approval-rules`, then delete an object that you do not need |
| 403 | `gate.limit-group-reach` | An access limit names a group, and the caller may not manage groups with `server:manage-groups`. The server stores nothing. | Ask a holder of `server:manage-groups` to save the limit |
| 503 | `gate.unavailable` | The server has no policy engine, or the engine does not answer. For a gate at `state.write`: the server cannot read the held locks. For an access limit that names a group: the server cannot decide if the caller may manage groups. The server stores nothing. | Check the server with `curl "$SERVER/health/ready"`, then repeat the call |
