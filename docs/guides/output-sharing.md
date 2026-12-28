# Output sharing

This guide shows the actions that read the outputs of a stack or a workspace,
and the namespace setting that decides who can read the outputs of a new stack
or workspace.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A stack or a workspace can read the outputs of another one. A Pulumi stack
reference and an OpenTofu `terraform_remote_state` data source do this. The
stack or workspace that makes the outputs is the producer. The one that reads
them is the consumer.

## What this version does

- A person who holds `unit:read-outputs` reads the root outputs of the latest
  state of a stack or a workspace, and not the rest of the state.
- The server stores sharing rules. With the setting `namespace`, each new
  stack or workspace gets one rule that names its namespace.
- A job reads the outputs of another unit in its namespace through the
  outputs API. It needs both a rule on the producer and the current grants
  of the person who started the job.

## The actions

| Action | What it allows | Built-in roles that hold it |
| --- | --- | --- |
| `unit:read-outputs` | Read the root outputs of the latest state of a stack or a workspace, and nothing else. The value of a secret output of a workspace also needs `unit:read-secrets`. | Each role that holds `unit:read`: `viewer`, `auditor`, `secret-viewer`, `planner`, `writer`, `maintainer`, `admin`, and the account and site administrators |
| `unit:manage-sharing` | Save and remove sharing rules, and change the output sharing setting of a namespace | `admin`, and the account and site administrators |

`unit:read` does not include `unit:read-outputs`. A custom role that holds
`unit:read` and not `unit:read-outputs` cannot read outputs through a route
that reads outputs only. To give a person the outputs of a stack or a
workspace and not its whole state, make a custom role with `unit:read-outputs`
only.

## Read the outputs of a unit

The route answers the root outputs of the latest state of one stack or
workspace. It needs `unit:read-outputs` on the unit, and no other action. A
person who holds only that action reads the outputs through this route.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/outputs
```

```json
{
  "tool": "opentofu",
  "unitId": "ws-0123456789abcdefghij",
  "stateId": "sv-0123456789abcdefghij",
  "outputs": [
    {"name": "db_password", "secret": true},
    {"name": "vpc_id", "secret": false, "value": "vpc-0abc"}
  ]
}
```

- `outputs` holds one entry for each root output, ordered by name.
- A secret output has `"secret": true` and no `value`. The route never answers
  the value of a secret output. For a stack, a secret in an object or a list
  of a plain output stays a marker with the path of the secret.
- `stateId` names the state that the outputs come from. A new state has a new
  ID.

### Read during a Pulumi update

For a stack, `stateId` names the checkpoint that supplied the outputs.
During a journaled Pulumi update, the latest state for this read is the last
completed checkpoint. The server does not replay the running journal for
an output read. An owner who exports the stack can see newer changes from
that journal.

With a personal access token, list the units in the producer namespace.
Set `UNIT_ID` to the `unitID` of the stack and read its outputs.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/units
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/outputs"
```

If `updateRunning` is `true`, the outputs can be older than the work in
progress. After the update finishes, repeat the read. Check that
`updateRunning` is `false` and compare the two `stateId` values. If an
update fails or stops before it finishes, the previous completed
checkpoint still supplies the outputs. Before the first completed
checkpoint, a caller with access gets 404 and `unit.no-state`.

### Errors

| Status | Cause |
| --- | --- |
| 404 | The unit does not exist, the unit is in another namespace than the path, or the caller does not hold `unit:read-outputs` on the unit. The three answers are the same. |
| 404 | The caller holds `unit:read-outputs`, and the stack or workspace has no state yet because no update or upload has written one. The message names the unit and says that it has no state yet. The request writes no denial entry. |
| 409 | The client encrypted the state of the workspace. The server cannot read the outputs of such a state. It answers 409 with the code `unit.client-encrypted` to every caller, also to a caller that holds `unit:read`. It never answers an empty list for such a state. |
| 409 | A new state came in while the server checked or read the outputs. Send the request again. |
| 413 | The state is too deep or too large for a masked read. The error code is `stack.state-too-complex`. The state nests more than 100 levels, or the work of the read is more than 128 MiB. The server answers no output. |

## Read outputs from a job

A job can read the root outputs of another unit in the same namespace. The
server checks the sharing rule and the grants of the job starter at each
read. The rule must name the consumer unit, its current collection or its
namespace. A rule on a producer collection or namespace covers the units in
that collection or namespace.

In these examples both units belong to `acme`. Use the administrator's
personal token to [save a rule](#manage-sharing-rules) on the producer.
Use the unit ID of the producer for `UNIT_ID`.

| Producer | Job that reads the outputs | Body to save on the producer |
| --- | --- | --- |
| OpenTofu workspace | Pulumi stack `web/prod` | `{"consumer":"pulumi:acme/web/prod"}` |
| Pulumi stack | OpenTofu workspace `prod` | `{"consumer":"opentofu:acme/prod"}` |

For either tool, the job sends the following request with the job token of
the current step. The launcher gets the token. Do not copy it into a
script or a log.

```http
GET /api/dustpan/v1/namespaces/acme/units/{unit_id}/outputs
```

The starter needs `unit:read-outputs` on the producer. The response holds
the outputs that a rule shares. A rule shares each plain output, or
[only the outputs that it names](#choose-the-outputs). The response leaves out
every other output, with its name. So a job does not learn of a secret output
that no rule names, even if the starter holds `unit:read-secrets`. An OpenTofu
route that reads one output by its ID answers 404 for such an output, as for an
unknown one.

If no rule allows the read, the job gets 403. The response includes these
fields:

```json
{
  "code": 403,
  "errorCode": "access.denied",
  "message": "No sharing rule allows this job to read outputs. Run GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/sharing-rules on the producer."
}
```

To check the rule, run this command with the personal token of an
administrator of the producer. Check the rules of the collection and
namespace too if the producer uses those rules.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/sharing-rules"
```

| Status | What to check |
| --- | --- |
| 403 | Check the rule and the starter's `unit:read-outputs` grant on the producer. Repeat the outputs request after the change. |
| 404 | Check the producer ID with `GET /api/dustpan/v1/namespaces/acme/units`. A job cannot distinguish a hidden producer from a missing one. |
| 409 | A new state of the workspace came in while the server read the outputs. Send the request again. A route of the TFE-compatible API answers 403 in this case. |
| 429 | The job token reached its limit on repeated refusals. Wait for the window to end before you retry. |
| 500 | If the server cannot write the audit entry, the job gets no outputs. Check the audit store before you retry. |

## What a person with only `unit:read-outputs` can read

| Route | Answer |
| --- | --- |
| `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/outputs` | 200 |
| `GET /api/v2/workspaces/{id}/current-state-version-outputs` (OpenTofu) | 200. A sensitive output has no value in the list. |
| `GET /api/v2/state-version-outputs/{id}` of the current state version (OpenTofu) | 200 for a plain output. A sensitive output needs `unit:read-secrets` and answers 403 without it. |
| `GET /api/v2/state-version-outputs/{id}` of an older state version | 403. An older state can hold a value that the owner rotated, so this route needs `unit:read`, and `unit:read-secrets` for a sensitive output. |
| Every route that answers a whole state: the export of a stack, the current state version, the download and the list of state versions | 403 |

For OpenTofu, the 403 applies to every other route of the workspace, not only
to the routes of the state. A person who holds `unit:read-outputs` and no
other action on the workspace gets 403 where a person with no action on it
gets 404.

An OpenTofu `terraform_remote_state` data source and a Pulumi stack reference
read the whole state of the other unit. They need `unit:read` on it for a
person. A person who holds only `unit:read-outputs` cannot use them: a stack
reference fails with 403, and `terraform_remote_state` fails because that
person cannot read the organization. The rules for the outputs API do not give
access to a stack export or a state download.

A principal that holds `unit:read-outputs` and `unit:read` on a unit reads the
state as before.

### A state that the client encrypted

OpenTofu can encrypt the state on the client. The server cannot read such a
state, so it cannot reduce it to its outputs.

- `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/outputs` answers
  409 to every caller for a workspace with such a state, also to a person who
  holds `unit:read`.
- The outputs routes of the TFE-compatible API answer 409 to a person who
  holds `unit:read-outputs` and not `unit:read`. A person who holds
  `unit:read` reads the state as before.

### Audit of output reads

When the sharing check refuses a read, the audit entry in the producer
namespace has the action `unit:read-outputs`, the outcome `denied` and the
name of the check. For a read through the API, the entry includes three
fields from the request.

| Field | What it shows |
| --- | --- |
| `sourceIP` | The client address that the server observed. |
| `userAgent` | The user agent of the client, within the audit log size limit. |
| `requestID` | The ID in the `X-Request-ID` response header. |

An administrator can [read the audit log](audit-log.md) and match the
request ID to the refusal. The response includes no output value.

For a personal token, the server writes the first refusal in a window of
1 minute for the same person, action, API, tool and namespace. Repeated
requests still get the refusal. A failure to write the entry does not
change that response.

For a job token, the limit is one refusal per minute across producers.
Further denied reads get 429 until the window ends. The server records
each allowed job read. If the audit write fails, the job gets 500 and no
outputs. For a person, only the read of a sensitive output of a workspace
writes an entry of the kind `tool-operation`.

A job that asks for a unit of another namespace, or for a unit that does not
exist, gets 404. The server writes a denied entry with the check `caller` or
`producer`. The entry names the job, the token ID, and the namespace and unit
ID of the request path. It is in the namespace of the path when that namespace
exists, else in the namespace of the job. An OpenTofu outputs route names a
workspace or a state version by its ID alone: when the ID does not exist, the
entry has the check `producer`, is in the namespace of the job, and shows the
namespace of the path as `(unknown)`.

The server writes at most one denied entry for each job token in each minute.
The next entry of the token gives the count of the refusals that it did not
record one by one, for example `; 12 further refusals since the last entry`.
When the token makes no further request, an entry with the subject
`denial-limiter` gives that count after the minute ends, at the next refusal
of any job.

## The output sharing setting

The setting `outputSharing.newUnitDefault` of a namespace decides the sharing
rule of each new stack and workspace of the namespace.

| Value | What a new stack or workspace gets |
| --- | --- |
| `nobody` | No sharing rule. This is the default. |
| `namespace` | One sharing rule that names its namespace. |

A namespace that never changed the setting reads `nobody`. A change of the
setting applies to the stacks and workspaces that the namespace makes later. It
changes no rule of a stack or workspace that exists.

### Read the setting

The read needs `namespace:read` on the namespace.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/output-sharing
```

```json
{"newUnitDefault":"nobody"}
```

### Change the setting

The change needs `unit:manage-sharing` on the namespace. A grant on a stack,
a workspace or a collection does not reach the setting.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X PUT -H @- \
  -H "Content-Type: application/json" \
  -d '{"newUnitDefault":"namespace"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/output-sharing
```

The answer is 200 with the setting as stored:

```json
{"newUnitDefault":"namespace"}
```

### Errors

| Status | Cause |
| --- | --- |
| 400 | The body is not one JSON object with the field `newUnitDefault`, the value is not `nobody` or `namespace`, or the body has another field. The setting does not change. |
| 403 | The caller does not hold the action of the route on the namespace. The setting does not change. |
| 404 | The namespace does not exist. |
| 409 | The namespace moved to another installation during the change. Send the request again. |

## Manage sharing rules

A producer can be a unit, a collection or a namespace. To save, change or remove a
rule, you need `unit:manage-sharing` on that producer. To list its rules, you
need `unit:read-access`, `collection:read-access` or `namespace:read-access`
on the unit, collection or namespace, respectively.

Set `TOKEN` to your personal access token. Use the address of your server
and the name of your namespace in place of the examples.

```sh
BASE=https://dustpan.example.com/api/dustpan/v1/namespaces/acme
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$BASE/units"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$BASE/collections"
```

Set `UNIT_ID` to the `unitID` of the producer stack or workspace. Set
`COLLECTION` to the name of the producer collection. To check the first rule,
change the setting to `namespace` as shown above. Make a stack in a project
that has a [placement rule](collections-and-placement.md).

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H "Content-Type: application/json" -d '{"stackName":"new-producer"}' \
  https://dustpan.example.com/api/stacks/acme/web
```

Read the list of units again and use the ID of `new-producer` for `UNIT_ID`.
The first list below shows one rule for `acme`. The example saves a second
rule for the collection. Run the list again to see both rules in ID order.
Each save answers 201. For each removal, set `RULE_ID` to the `id` of the
rule you want to remove. A removal answers 204.

### Choose a consumer

| Consumer | Example value of `consumer` |
| --- | --- |
| The producer namespace | `acme` |
| A collection in that namespace | `acme/payments` |
| A stack in that namespace | `pulumi:acme/web/prod` |
| A workspace in that namespace | `opentofu:acme/prod` |

A rule can name a consumer only in the producer namespace. The server
looks up the consumer when you save the rule. For units and collections,
the rule keeps the stable ID. A rename keeps the rule. If you remove
a unit or collection and make another with the same name, the new one does
not get the old rule.

### Rules on a unit

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$BASE/units/$UNIT_ID/sharing-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H "Content-Type: application/json" -d "{\"consumer\":\"acme/$COLLECTION\"}" \
  "$BASE/units/$UNIT_ID/sharing-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X DELETE -H @- \
  "$BASE/units/$UNIT_ID/sharing-rules/$RULE_ID"
```

### Rules on a collection

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H "Content-Type: application/json" -d '{"consumer":"acme"}' \
  "$BASE/collections/$COLLECTION/sharing-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$BASE/collections/$COLLECTION/sharing-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X DELETE -H @- \
  "$BASE/collections/$COLLECTION/sharing-rules/$RULE_ID"
```

### Rules on a namespace

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H "Content-Type: application/json" -d '{"consumer":"acme"}' "$BASE/sharing-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$BASE/sharing-rules"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X DELETE -H @- "$BASE/sharing-rules/$RULE_ID"
```

### Choose the outputs

A rule shares each plain output of the producer, unless its body names
outputs. Two lists limit the rule:

| Field of the body | What the rule shares |
| --- | --- |
| No `outputs` | Each plain output, also one that a later update adds. |
| `outputs` | Only the plain outputs with these names. An empty list shares no plain output. |
| `secretOutputs` | The secret outputs with these names. |

Each list holds at most 100 names, each at most 256 bytes. A name can be in one list
only. A rule must share something: an empty `outputs` needs a name in
`secretOutputs`. To end the sharing, remove the rule.

**No secret value reaches a job yet.** For an output in `secretOutputs`, the
job gets the name and the mark `"secret": true`, and no value. The field
`valueDelivered` of the answer is `false`.

Save a rule that shares one output:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -i -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"consumer":"opentofu:acme/prod","outputs":["vpc_id"]}' \
  "$BASE/units/$UNIT_ID/sharing-rules"
```

The answer shows the rule. The header `ETag` holds its version, for
example `"1"`:

```json
{
  "id": "osr-0123456789",
  "consumer": {"kind": "unit", "namespace": "acme", "id": "ws-0123456789"},
  "sharesEachPlainOutput": false,
  "outputs": [{"name": "vpc_id", "state": "plain"}],
  "secretOutputs": [],
  "warnings": []
}
```

The `state` of a name says what the present state of the producer has:

| `state` | Meaning |
| --- | --- |
| `plain` | The state has this output, and it is not secret. |
| `secret` | The state has this output, and it is secret. |
| `not-found` | The state has no output with this name. When a later update adds it, the rule shares it if it fits the list: a plain output in `outputs`, a secret one in `secretOutputs`. |
| `unknown` | The server does not tell. The producer is a collection or a namespace, you do not hold `unit:read-outputs` on the unit, or the server could not read the state. The answer to a change with an `Idempotency-Key` always has it. |

When an output in `outputs` turns secret, the rule stops sharing it. The answer then
has a warning with the `kind` `secret-output-not-shared`. A warning with the `kind`
`secret-output-shared` lists the secret outputs that the rule shares.

To change the lists, read the rule and send its version in `If-Match`. The
new lists replace the old ones. The consumer of a rule cannot change.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -i -H @- \
  "$BASE/units/$UNIT_ID/sharing-rules/$RULE_ID"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -i -X PUT -H @- \
  -H "Content-Type: application/json" -H 'If-Match: "1"' \
  -d '{"outputs":["vpc_id","zone"]}' \
  "$BASE/units/$UNIT_ID/sharing-rules/$RULE_ID"
```

To send a change again safely, for example after a timeout, add an
`Idempotency-Key` header with a random value. A repeat with the same key, body and
`If-Match` gets the first answer, with the header `Idempotent-Replayed: true`, and
changes nothing. So it does not answer 412, although the rule has a new version. An
answer to a request with a key shows the state `unknown` for each output, and has no
warning `secret-output-not-shared`. The server keeps this answer for a repeat, and the
caller of a repeat may not hold `unit:read-outputs`. Read the rule to see the states. After an answer 413 or 428, use a
new key for the next request.

A running job gets the change at its next read. When two rules
name the same job, the job gets each output that one of them shares. So a
rule with a list does not limit another rule that shares each plain output.
The same requests work for the rules of a collection and of a namespace.

### Refused rule changes

| Status | What to do |
| --- | --- |
| 400 | A rule cannot name a person or a consumer in another namespace. Use `GET $BASE/units` to find a unit instead. For a name that is not valid, the message says which list and which name. |
| 400 with `request.if-match-invalid` | Send one version in quotes, as the `ETag` header has it. |
| 412 | The rule changed since you read it. Read the rule and send the request again. A removal reads the rule again itself, and gives this answer only after five changes in a row by somebody else. |
| 413 | The body is larger than 512 KiB. A request with an `Idempotency-Key` and a body larger than 1 MiB gets 400 with `request.body-invalid`. |
| 428 | Send the version of the rule in the `If-Match` header. |
| 409 with `request.idempotency-key-in-progress` or `request.idempotency-key-lost` | Another request with this key runs. Send the request again later. |
| 400 with `request.idempotency-key-invalid` | Send a key of 1 to 255 printable ASCII characters. |
| 400 with `request.idempotency-key-unavailable` | This server keeps no records of keys. Send the request without the header. |
| 422 with `request.idempotency-key-reused` | You used this key for another change. Send a new key. |
| 403 | Ask an administrator to check your action on the producer. |
| 404 | Check the producer, local consumer and rule ID. A rule belongs to one producer. |
| 409 | The rule exists or the producer has 100 rules. Run the list command for that producer and check the consumer IDs before you remove a rule. If the namespace moved, send the request again. |

## Audit

Each save, change or removal of a rule writes an audit entry in the same transaction
in the producer namespace. It names the actor, the producer, the consumer,
the action `unit:manage-sharing` and the rule ID. It also holds the names in
both lists, for a change before and after it.

Each change of the setting writes one audit entry in the namespace, in the
transaction of the change. The entry has the action `unit:manage-sharing`, the
namespace as its object, and the change of `outputSharing.newUnitDefault` from
the old value to the new value. A change by a caller without the action
writes an entry with the outcome `denied`. When the server refuses the same
principal and action again within 1 minute, it counts the refusal and writes no
new entry (see
[The limit on repeated denials](audit-log.md#the-limit-on-repeated-denials)).
A read writes no entry.

## Repair a stored value that is not valid

A read of a stored value that is not `nobody` or `namespace` answers 500 and
no value. A row of another version could hold such a value. To repair it, send
a change with a valid value. The change replaces the stored value. The audit
entry records the old value as `invalid:` followed by the quoted stored value.

## Backup and restore

A backup holds the setting of each namespace. A restore refuses a backup whose
setting of a namespace is not `nobody` or `namespace`.
