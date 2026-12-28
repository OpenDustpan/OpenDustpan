# Collections and placement rules

This guide shows how to make and delete a collection, how to move a unit into
a collection, and how to write the placement rules of a namespace.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A collection is a named set of units in one namespace. Each unit is in one
collection at most. Collections do not nest. A grant on a collection gives its
rights to the units in it. See [Roles and grants](roles-and-grants.md).

A placement rule chooses the collection of a new stack from its project name
and its stack name. See [Placement rules API](../reference/placement-rules-api.md)
for the pattern rules and the full list of the routes.

A new namespace gets a collection named `default` and one catch-all rule per
tool unless the create request opts out. The catch-all rules place every new
stack and workspace in `default`. An administrator can delete the rules and
the collection again.

For OpenTofu, the `project` of the `cloud` block names the collection when it
matches. The project wins over the rules. The rules apply when no project is
set or when the project names no collection.

The examples use a token in `$TOKEN` and the host `dustpan.example.com`.

## Make a namespace

`POST /api/server/namespaces` makes a namespace. The caller needs
`server:create-namespace`. The answer is `201`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"name":"acme"}' \
  https://dustpan.example.com/api/server/namespaces
```

The new namespace holds a collection named `default` and two catch-all rules,
one for `pulumi` and one for `opentofu`. Each rule has the patterns `*` and
`*` and names the ID of `default`. The server writes one audit entry for the
collection and one for each rule in the same transaction as the namespace.

To skip the default, set `defaultPlacement` to `false`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"name":"acme-strict","defaultPlacement":false}' \
  https://dustpan.example.com/api/server/namespaces
```

The strict namespace holds no collection and no rule. A CLI create there is
refused until the administrator adds a collection and a rule. Namespaces made
before this default existed keep their data and get no backfill.

## Make a collection

`POST /api/dustpan/v1/namespaces/{namespace}/collections` makes a collection.
The caller needs `collection:create` on the namespace. The answer is `201`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"name":"payments"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/collections
```

The body holds one field, `name`. Unknown fields are refused. The name rules
are these:

- 3 to 40 characters.
- ASCII letters, digits, `-`, `_` and spaces. A `-`, a `_` or a space is never
  the first or the last character. The server does not limit how many of
  them follow each other, so `pay  ments` (two spaces) is a valid name.
- The first and the last character are a letter or a digit.
- Names are unique without regard to case. `Payments` and `payments` are the
  same name.

An invalid name gets `400` with the code `collection.invalid-name`. A name that
is taken gets `409` with the code `collection.already-exists`.

The answer holds `id`, `namespace`, `name` and `createdAt` in Unix seconds:

```json
{"id":"col-payments","namespace":"acme","name":"payments","createdAt":1767225600}
```

The server makes the ID. The value above is an example, not an ID to choose.

## Read collections

| Route | Action | Answer |
| --- | --- | --- |
| `GET /api/dustpan/v1/namespaces/{namespace}/collections` | `collection:read` on the namespace | `200` with `collections` |
| `GET /api/dustpan/v1/namespaces/{namespace}/collections/{collection}` | `collection:read` on the collection | `200` |

The list returns every collection of the namespace, ordered by name. It has no
paging parameters in this release. Both read routes return the stable `id`.
Use this ID in placement rules. A name is a label only.

## Delete a collection

`DELETE /api/dustpan/v1/namespaces/{namespace}/collections/{collection}` answers
`204`. The caller needs `collection:delete`.

A collection that still holds a live unit cannot be deleted. The answer is `409`
with the code `collection.not-empty`. Move the units first, as described below.
The server also deletes the
[unit defaults of the collection](../reference/unit-settings-api.md#unit-defaults-of-a-collection).
The server deletes the memberships of the soft-deleted units in the same
transaction.

A collection that a placement rule names cannot be deleted either. The answer
is `409` with the code `collection.rule-named`. Delete the rule first with
`DELETE /api/dustpan/v1/namespaces/{namespace}/placement-rules/{rule}`.

## Move a unit into a collection

Move a unit with `PUT /api/inventory/unit-collection`. The route takes the unit
as a query value, and the new collection in the body:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X PUT -H @- \
  -H "Content-Type: application/json" \
  -d '{"collection":"payments"}' \
  "https://dustpan.example.com/api/inventory/unit-collection?unit=pulumi:acme/payments/api-prod"
```

The unit has the form `<tool>:<namespace>/<name>`. For a Pulumi stack, the tool
is `pulumi` and the name is `<project>/<stack>`, so the unit above is the stack
`api-prod` of the project `payments`. For an OpenTofu workspace, the tool is
`opentofu` and the name is the name of the workspace. A unit that does not exist
gets `404` with the code `unit.not-found`.

The caller needs these actions:

| Action | On |
| --- | --- |
| `unit:move` | The unit |
| `unit:manage-access` | The unit |
| `collection:create-unit` | The target collection |
| `collection:manage-access` | The target collection |
| `collection:manage-access` | The source collection, when the unit is in one |

Moving a unit out of a collection that holds a manual lock also needs
`unit:manage` on the unit. See [Manual locks](manual-locks.md).

The answer holds the unit, the new collection and the previous collection:

```json
{"unit":"pulumi:acme/payments/api-prod","collection":"payments","previousCollection":"billing"}
```

`previousCollection` is empty when the unit was in no collection. The audit
entry of the move names the source and the target.

A move that finds a different source than the one the caller expects gets `409`
with the code `collection.changed`. Read the unit again, and retry.

A unit in a collection falls under the gate configuration of the collection. The
move gets `409` with the code `collection.gate-conflict`, and changes nothing,
in these cases:

- The unit and the target collection both have an approval rule, or both have a
  path set, with the same ID. A gate names a rule or a path set by its ID, so the
  server cannot tell which of the two holds.
- The unit and the target collection both have an ownership rule with the same ID.
- The unit has a gate with the ID of a `final` gate of the target collection.

The audit log gets a denied entry of `unit:move` for the refused move. The
message names the ID. To keep an object of the unit, save it with another ID
first and change the gates that name it. Then delete the old object, and move
the unit. See the
[Gate configuration API](../reference/gate-config-api.md).

## Placement rules

A placement rule names the collection of a new stack. A rule has a `tool`, a
`project` pattern, a `stack` pattern and a `collectionID`. The rules of a namespace
are ordered. The first rule that matches a new stack names its collection. A
later rule does not apply.

Rule reads return both `collectionID` and `collection`, the current name.
Writes require `collectionID` and refuse `collection`, also when both fields
are present. The ID must belong to a collection in the same namespace.
If someone deletes a collection and makes it again, the new collection gets
a different ID. It does not take the placement rules of the old collection.

A pattern is a glob. A `*` matches any run of characters, and nothing else is a
wildcard. The full rules are in the [placement rules reference](../reference/placement-rules-api.md).

When the Pulumi CLI makes a stack, for example with `pulumi stack init`, the
server puts the new stack in the collection of the first rule that matches. The
CLI sends no collection, and you do not set one.

- The caller needs `collection:create-unit` on that collection. Without it, the
  answer is `403`, and the server makes no stack.
- When no rule matches, the server refuses to make the stack. The answer is
  `422` with the code `placement.no-match`. The message names the tool, the
  project and the stack of the Pulumi stack, the namespace, and the command to
  run, for example `no placement rule matches pulumi stack "payments"/"api-prod"
  in namespace acme: run opendustpan placement add --tool pulumi`. The route
  that adds a rule is `POST /api/dustpan/v1/namespaces/{namespace}/placement-rules`.
  A namespace that you made with the default placement has a catch-all rule, so
  this refusal does not occur there until you delete that rule. To allow every
  stack again, add a last rule with the patterns `*` and `*`.
- The server makes the stack and its place in the collection in one
  transaction. A stack never exists without its collection.
- The same transaction writes one audit entry of the kind `change` with the
  action `collection:create-unit`. The entry names the caller, the stack, its
  stable stack ID and the rule that placed it. A refused create writes no
  `change` entry. A change of the tags of a stack writes its own `change`
  entry with the action `unit:manage`, which names each tag key that changed
  and never a tag value.
- A server that keeps no placement rules makes no stack. The answer is `501`
  with the code `placement.unavailable`.

### A new OpenTofu workspace

OpenTofu makes a workspace on first use, for example with `tofu init` or with
the first lock of a workspace. The `project` of the `cloud` block names the
collection when a collection of that name exists in the namespace. The project
wins over the rules. When no project is set, or when the project names no
collection, the server places the workspace by the first matching rule. A rule
for a workspace has the `tool` `opentofu`. The server matches the rules with
the project `*`, and the `stack` pattern of the rule matches the name of the
workspace.

When the project names an existing collection, the workspace goes there with
no rule needed:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"data":{"type":"workspaces","attributes":{"name":"payments-web","project":"payments"}}}' \
  https://dustpan.example.com/api/v2/organizations/acme/workspaces
```

Then point the CLI at that workspace and run `tofu init`:

```hcl
terraform {
  cloud {
    hostname     = "dustpan.example.com"
    organization = "acme"
    workspaces {
      name = "payments-web"
    }
  }
}
```

```sh
tofu init -input=false -no-color
```

This example uses a collection named `platform` for rule placement. Create it first.
Read its ID, then write the rule. These commands use `jq` to read the JSON:

```sh
PLATFORM_COLLECTION_ID=$(printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/collections/platform | jq -r '.id')

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d "{\"tool\":\"opentofu\",\"project\":\"*\",\"stack\":\"*\",\"collectionID\":\"$PLATFORM_COLLECTION_ID\"}" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/placement-rules
```

The refusals are the same as for a stack. The caller needs
`collection:create-unit` on the collection (`403` without it). When no rule
matches, the answer is `422` with the code `placement.no-match`, and the server
makes no workspace. The message names the tool, the workspace and the namespace, and it shows no
project, for example `no placement rule matches opentofu workspace "ws1" in
namespace acme: set "project" in the cloud block to an existing collection,
make the collection, or run opendustpan placement add --tool opentofu`. A server that keeps no placement rules answers `501` with the
code `placement.unavailable`.

### A unit in no collection

A stack or a workspace that is in no collection takes no new write. This holds
for a stack from before collections existed, or a stack that came back from an
old backup. The server refuses these writes with `409` and the code
`unit.no-collection`:

- For a workspace: the lock and the state write.
- For a stack: the creation and the start of an update, a checkpoint write, a
  journal batch, a stack import and a restore.

The message names the command that moves the unit into a collection:
`PUT /api/inventory/unit-collection`. After the move, repeat the request. Reads
stay allowed. Each refusal of a request that has a sign-in writes an entry to
the audit log with the reason "stack in no collection".

The server does not refuse these requests for a stack in no collection, because
they only manage metadata or the lease of an update that already runs: stack
tags, stack create, stack delete, stack rename, lease renewal, engine events,
update completion, update cancel, and the encrypt and decrypt calls of the
secrets provider. A stack create puts the new stack in a collection, and a
rename keeps the collection of the stack. A running update cannot start on a
stack in no collection, and a stack in a collection cannot go back to none.

### Routes and actions

| Route | Action | Answer |
| --- | --- | --- |
| `GET /api/dustpan/v1/namespaces/{namespace}/placement-rules` | `namespace:read-placement-rules` | `200` with the rules in order |
| `POST /api/dustpan/v1/namespaces/{namespace}/placement-rules` | `namespace:manage-placement-rules` | `201` with the new rule |
| `GET /api/dustpan/v1/namespaces/{namespace}/placement-rules/{rule}` | `namespace:read-placement-rules` | `200` |
| `PUT /api/dustpan/v1/namespaces/{namespace}/placement-rules/{rule}` | `namespace:manage-placement-rules` | `200` |
| `DELETE /api/dustpan/v1/namespaces/{namespace}/placement-rules/{rule}` | `namespace:manage-placement-rules` | `204` |

### Add a rule

Without `position`, a new rule goes to the end of the list. With `position`, the
rule goes to that place, and the rules from that place move down by one.

This example uses a collection named `payments-prod`. Create it first.

```sh
PAYMENTS_PROD_COLLECTION_ID=$(printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/collections/payments-prod | jq -r '.id')

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d "{\"tool\":\"pulumi\",\"project\":\"payments\",\"stack\":\"prod*\",\"collectionID\":\"$PAYMENTS_PROD_COLLECTION_ID\"}" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/placement-rules
```

A namespace holds at most 100 rules. The pattern grammar and the limits are
provisional: a pattern holds 1 to 64 characters of ASCII letters, digits, `.`,
`_`, `-` and `*`, with at most 3 `*` characters and no two next to each other.
The match is case sensitive.

### Order the rules

A rule that an earlier rule hides is refused with `409` and the code
`placement.conflict`. A rule is hidden when every name that it matches is also
matched by an earlier rule. Put the narrower rule first. For example, a rule
with the project `payments` and the stack `*` hides a later rule with the project
`payments` and the stack `prod*`. Put the `prod*` rule first.

### Change and delete a rule

`PUT` replaces the `tool`, `project`, `stack` and `collectionID`. All four are
required. A `position` moves the rule.

`DELETE` deletes the rule and closes the gap in the positions. The stacks that
the rule placed keep their collections. A collection that a rule names cannot
be deleted. Delete the rule first.

### A rule does not give a right

A rule only chooses a collection. The caller that makes the stack still needs
`collection:create-unit` on that collection.

A rule change does not move a stack that exists. A rule applies only to a new
stack.

## Errors

| Code | Status | Meaning |
| --- | --- | --- |
| `collection.invalid-name` | `400` | The name does not follow the rules. |
| `collection.already-exists` | `409` | Another collection has the name, without regard to case. |
| `collection.not-found` | `404` | The collection does not exist. |
| `collection.not-empty` | `409` | The collection holds a live unit. |
| `collection.rule-named` | `409` | A placement rule names the collection. Delete the rule first. |
| `collection.changed` | `409` | The source collection of a move is not the one the caller expects. |
| `collection.gate-conflict` | `409` | The gate configuration of the unit conflicts with the target collection of a move. |
| `unit.no-collection` | `409` | A step needs a unit that is in a collection, and the unit is in none. |
| `placement.collection-id-required` | `400` | The rule needs `collectionID`. A name in `collection` is not a write field. |
| `placement.invalid-collection-id` | `400` | The ID has an invalid form. Read the collection to get its `id`. |
| `placement.conflict` | `409` | A rule is hidden by an earlier rule. |
| `placement.no-match` | `422` | No rule matches a new stack, so the server does not make it. |
| `placement.unavailable` | `501` | The server keeps no placement rules, so it cannot place a new stack. |
