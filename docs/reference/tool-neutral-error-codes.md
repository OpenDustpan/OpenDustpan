# Error codes of the tool-neutral APIs

Each error answer of a tool-neutral API has the stable field `errorCode`. A
program selects its action from `errorCode` and never from the text of
`message`. A code never changes its meaning, and the server keeps every code.
The text of `message` can change.

This page lists the codes that all tool-neutral APIs share, and the codes of
the inventory API, the context API and the audit API. The pages of the
notification destinations API, the profiles API and the
[unit settings API](unit-settings-api.md) list their own codes.

## The body

```json
{"code": 404, "message": "deleted unit not found", "errorCode": "unit.deleted-not-found"}
```

`code` is the HTTP status. It is not the machine code. Some answers have more
fields:

- `errorArgs` holds the arguments of the code. An answer with the header
  `Retry-After` has the argument `retryAfterSeconds`, the same number of
  seconds.
- `positions` holds the positions of the entries of a list in the request that
  the server refuses. The first entry is 1.
- `reauthenticate` holds the path that starts a new sign-in, for the refusal
  of a sign-in that is too old.

Each error answer has the header `Cache-Control: no-store`.

## Shared codes

The server refuses each API request with a query that it cannot read, also when
the token is not valid. Examples are a raw semicolon and a bad percent escape.
Send a semicolon as `%3B` and a percent sign as `%25`, with `&` between the
pairs.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.invalid-query` | The server cannot read a part of the query |
| 400 | `namespace.invalid-name` | The name of the namespace is not valid |
| 400 | `instance.invalid-id` | The instance ID of a `DELETE /api/server/instances/{id}` request has a character that is not allowed, or a wrong length |
| 400 | `agreement.invalid-id` | The ID of a `DELETE /api/dustpan/v1/audit-signing-keys/{id}` or `DELETE /api/dustpan/v1/bootstrap-tokens/{id}` request does not have the form of such an ID |
| 401 | `auth.unauthenticated` | The request has no valid token and no valid session |
| 401 | `session.ended` | The session ended before the server read the complete request. The server made no change. Sign in again |
| 401 | `session.ended-by-time` | The console session ended because of its idle limit or its maximum length, and for no other cause |
| 403 | `access.denied`, `access.ip-not-allowed`, `session.csrf`, `session.other-site` | See the error codes of a 403 answer |
| 404 | `namespace.not-found` | No namespace with this name |
| 404 | `instance.not-found` | No instance version row has this ID |
| 404 | `agreement.not-found` | No recorded audit signing key or bootstrap admin token has this ID |
| 409 | `agreement.key-in-use` | The server that answers signs its audit checkpoints with this key. Start each instance with `--audit-checkpoints=false` and without `--audit-signing-key-file` and `--audit-verify-keys-file`, then delete the key |
| 400 | `storecheck.invalid-target` | The target of a store check is not `blobs` or `backup` |
| 404 | `storecheck.not-found` | No store check has this ID, or the ID has a form that the server never makes |
| 409 | `storecheck.running` | Another store check runs. One check runs at a time |
| 409 | `storecheck.cooldown` | A store check on this target ended less than 15 minutes ago |
| 409 | `storecheck.refused` | The installation is in maintenance mode or a restore runs |
| 409 | `storecheck.no-target` | The server has no store for the target, for example no backup target |
| 409 | `namespace.fenced` | A failover moved the namespace during the request |
| 409 | `request.idempotency-key-lost` | A newer request took the `Idempotency-Key` before this request ended |
| 413 | `stack.state-too-complex`, `state-version.too-complex` | The server refuses the state for a masked read, for one of three causes. The state nests more than 100 levels. The work of the read is more than 128 MiB. A sensitive mark of the state names a value that the server cannot find with one rule. This is a mark of more than 101 tokens, or a mark that goes below a dynamic wrapper in an ambiguous way. The third cause applies to `state-version.too-complex` only: a Pulumi stack has no dynamic wrapper rule. For the third cause, the state is neither too deep nor too large. `stack.state-too-complex` is the code of a Pulumi stack and of the outputs route. `state-version.too-complex` is the code of an OpenTofu state version |
| 421 | `namespace.not-home` | The namespace has another primary installation |
| 429 | `auth.rate-limited` | Too many failed sign-ins from this address |
| 500 | `server.internal` | An error that the server does not classify. The message is `internal error` |
| 503 | `maintenance.in-maintenance` | The installation is in maintenance mode |
| 503 | `schema.binary-below-minimum` | The binary version of this server is below the minimum binary version of the database schema, so this server cannot write. The arguments are `binaryVersion` and `minimumVersion` |
| 503 | `worker.absent` | No worker claimed or renewed a claim for 2 lease periods of the worker. The server refuses a request that starts a durable operation. Start a worker with `opendustpan serve --components worker` |

## Inventory API

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.invalid-query` | A query value is missing or not valid, for example `organization` or the `unit` of a move, or a `pageToken` belongs to another query |
| 400 | `request.body-invalid` | The body is not the body that the route needs |
| 400 | `request.invalid-object` | The object of the request is not valid |
| 400 | `request.idempotency-key-unavailable` | The server cannot keep `Idempotency-Key` answers |
| 400 | `collection.invalid-name` | The name of the collection is not valid |
| 400 | `unit.invalid-name` | The name of the unit does not follow the name rules of its tool |
| 400 | `view.invalid` | The saved view is not valid |
| 400 | `lock.reason-required` | A lock needs a reason |
| 400 | `lock.invalid-target` | The lock target is not valid |
| 400 | `audit.reason-invalid` | The reason is not valid |
| 403 | `view.not-person` | The caller is not a person: sign in as a person to use saved views |
| 403 | `gate.denied`, `gate.limited` | A gate or an access limit refused a state write |
| 403 | `gate.limit-principal` | An access limit covers the object, and the server cannot evaluate a limit for this kind of principal yet |
| 404 | `unit.not-found` | No unit, no unit that the caller may read, or the unit is not in the collection |
| 404 | `unit.deleted-not-found` | No deleted unit with this name |
| 404 | `collection.not-found` | No collection with this name |
| 404 | `view.not-found` | No saved view with this name |
| 404 | `lock.target-not-found` | The object of the lock does not exist |
| 404 | `lock.not-locked` | The object has no lock |
| 409 | `collection.already-exists` | A collection with this name exists |
| 409 | `collection.not-empty` | The collection holds units |
| 409 | `collection.changed` | The collection changed during the request |
| 409 | `collection.gate-conflict` | The gate configuration of the unit conflicts with the target collection |
| 409 | `unit.no-collection` | The unit is in no collection |
| 409 | `collection.move-out-locked` | The unit cannot leave a locked collection |
| 409 | `unit.name-taken` | A live unit holds the name: send a new name in the restore body |
| 409 | `view.already-exists` | A saved view with this name exists |
| 409 | `view.limit` | The person has the maximum number of saved views |
| 409 | `lock.already-locked` | The object has a lock |
| 409 | `lock.not-holder` | The caller does not hold the lock |
| 409 | `lock.changed` | The lock changed during the request |
| 409 | `lock.locked` | A lock refuses the change |
| 409 | `gate.rule-failed` | A gate failed to evaluate, so the server refuses the state write |
| 501 | `unit.history-unavailable` | The inventory store keeps no change log |
| 503 | `gate.unavailable` | The gates could not decide a state write |

## Context API

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.body-invalid` | The body has no known section |
| 400 | `request.invalid-query` | The `include` query value is not valid |
| 400 | `context.invalid` | The context is not valid |
| 400 | `context.unknown-section` | The context has a section that the server does not know |
| 404 | `context.object-not-found` | No object, or no object that the caller may read |
| 404 | `context.not-set` | The object has no context from the API to clear |
| 409 | `context.field-from-code` | The field comes from the code of the unit: change it in the `opendustpan` output |
| 409 | `context.unit-deleted` | The unit is in the deleted state: restore it first |

## Audit API

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.invalid-query` | The `organization` query value is missing. Or the request holds `page[number]` or `page[size]`, which the list no longer reads. Or `objectID` is not valid or repeated. Or the server cannot read a part of the query |
| 400 | `request.page-size-invalid` | `pageSize` is not a decimal number from 1 to 200, or the request sends it twice |
| 400 | `request.page-token-invalid` | `pageToken` does not decode, is longer than 4096 bytes, the request sends it twice, or comes from another scope |
| 400 | `request.invalid-path` | The sequence in the path is not a positive number |
| 400 | `request.invalid-object` | The object of the request is not valid |
| 404 | `namespace.not-found` | No namespace with this name |
| 404 | `audit.entry-not-found` | No entry at this sequence |
| 501 | `audit.entry-read-unavailable` | The store cannot read one entry: list the entries |
| 501 | `audit.object-list-unavailable` | The store cannot list the entries of one object: send the request without `objectID` |
| 500 | `audit.export-not-recorded` | The server could not write the audit entry of the export, so it sent no entries |

## First administrator API

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `first-administrator.code-invalid` | The code is wrong, used, expired, or for another person. One text covers the four cases. Ask the operator for a new code with `POST /api/server/first-administrator` |
| 400 | `first-administrator.principal-invalid` | The principal is not an enabled person of the installation, or it is a service, a break-glass person, a temporary administrator, or a `dev:` user |
| 400 | `first-administrator.reason-invalid` | The reason is blank, has more than 500 characters, is not UTF-8, or has a control or format character |
| 409 | `first-administrator.already-made` | The server made the first administrator already, so the offer and the redeem do not work. To get an administrator again, run `opendustpan host create-temp-admin` on the server host |
| 409 | `first-administrator.grant-exists` | The person holds the `site-administrator` role already. The code is not used |

## Sign-in provider API

The audit entry of a refused create, change, rebind, disable or delete has the same
code as its reason.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 409 | `provider.password-other-directory` | The operator did not list the bind password reference of the provider for the new directory URL of a rebind. Nothing changed. Ask the operator to add the entry `<new directory URL>=<reference>` to `--stored-ldap-password-refs` |
| 400 | `provider.rebind-invalid` | The rebind body or subject attribute is not valid |
| 409 | `provider.directory-fixed` | The change names another directory URL. Only a rebind moves a provider to another directory |
| 409 | `provider.directory-in-use` | Another provider has this directory URL. One person would get two accounts |
| 400 | `provider.directory-url-invalid` | The directory URL is not valid |
| 400 | `audit.reason-invalid` | The audit reason is not valid |
| 409 | `provider.not-directory` | A rebind works for an LDAP provider only, and the ID belongs to another kind of provider |
| 409 | `provider.has-people` | People signed in with this provider ID before, and the server has no record of the provider. Use another ID, or restore a backup that has the record |
| 409 | `provider.subject-fixed` | The rebind names another subject attribute than the recorded one. It never changes: leave `subject` out, or use a new provider ID |

## Change order API

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `changeorder.invalid` | A field, a query value or a unit is not valid. The message names the first bad field. The message is the same for an unknown unit ID, a unit of another namespace and a unit that the caller cannot read. It names the index of the unit |
| 400 | `changeorder.reason-required` | A close has no reason |
| 400 | `request.idempotency-key-unavailable` | The server keeps no `Idempotency-Key` records: send the request without the header |
| 403 | `access.denied` | The caller can read each unit and lacks `changeorder:author` on one of them. The message names the action |
| 403 | `changeorder.not-author` | The caller is not an author of the change order |
| 403 | `changeorder.agent-denied` | An agent asked for a create or a close |
| 404 | `namespace.not-found` | No namespace with this name, or the caller cannot read it |
| 404 | `changeorder.not-found` | No change order with this ID, or the caller cannot read one of its units with `changeorder:read` |
| 409 | `changeorder.conflict` | The `version` of a close is not the current version: read the change order again |
| 409 | `changeorder.transition` | The change order cannot do this in its current state |
| 409 | `changeorder.finished` | The change order is closed, applied or expired |
| 409 | `changeorder.applying` | The change order is applying |
| 422 | `changeorder.limit` | The namespace has 1,000 open change orders, or a unit is in 16 open change orders |
