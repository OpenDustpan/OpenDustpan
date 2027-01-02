# Change orders

This guide shows how to create a change order of many stacks and workspaces,
list the change orders, read one, and close one.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A change order is one record for a change to many units of one namespace. It
holds a title, a description and the units of its revision. A change order
stays in the state `planning`, and the server starts no plan job for it yet.
Each answer shows the idle timeout of 30 days and the time when the change
order can expire. A durable reconcile runs each hour and ends an eligible idle
change order `expired`. An `applying` order is exempt, and a newer write moves
the timeout.

The examples use a token in `$TOKEN`, the host `dustpan.example`, and the
namespace `acme`. The person of the token needs:

- `namespace:read` on the namespace.
- `changeorder:read` on each unit of the change order, to read it.
- `changeorder:author` on each unit, to create and close it.

Each built-in role that holds `unit:read` also holds `changeorder:read`, for
example `viewer`. Each built-in role that holds `unit:run-plan` also holds
`changeorder:author`, for example `planner`.

## Find the unit IDs

A change order names each unit by its unit ID. The inventory list gives the unit
ID of each stack and workspace in the field `unitID`.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/units"
```

## Create a change order

`POST /api/dustpan/v1/namespaces/<namespace>/change-orders` with a title, an
optional description and the unit IDs of 1 to 100 units. Send a new random
`Idempotency-Key`. A second request with the same key and the same body gets
the first answer, and the server keeps one change order.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -H "Idempotency-Key: rotate-keys-1" \
  -d '{"title":"Rotate keys","description":"Rotate the keys of the network and the database.","units":["stk-network","ws-database"]}' \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/change-orders"
```

The server answers `201` with the change order in the state `planning` and
revision 1. The audit log gets one entry with the action `changeorder:author`
and one change for each unit.

## List change orders

`GET /api/dustpan/v1/namespaces/<namespace>/change-orders` returns one page.
Filter with `state`, `unit` and `author`, and page with `pageSize` and
`pageToken`.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/change-orders?state=planning"
```

The answer holds only the change orders that you can read on each unit.
`leftOut` counts the change orders of the page that the server left out. A
page can hold fewer items than `pageSize`. Read the next page with
`nextPageToken` until it is empty.

## Read a change order

`GET /api/dustpan/v1/namespaces/<namespace>/change-orders/<id>` returns the
change order and its current revision.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/change-orders/cho-abcdefghijklmnopqrstuvwxyz"
```

`idleTimeoutSeconds` is the effective idle timeout, 2592000 (30 days).
`expiresAt` is the end of the idle timeout: `updatedAt` plus 30 days. The next
hourly reconcile can end the change order at that time. A newer write moves the
time, and an `applying` order does not expire.

## Automatic expiry

The durable schedule `changeorder.reconcile` runs each hour. For an eligible
idle order, it changes the state to `expired`, increments the `version`, and
empties `expiresAt`. Read the order again with the command above to see the
result. The store checks the current order in the same transaction, so a close
or newer write after the reconcile listed the order prevents a stale expiry.

Each successful expiry writes an audit entry with the action
`changeorder:expire`, the subject `housekeeping:changeorder-expiry`, and the
change-order ID as `objectID`. The entry has the outcome `success` and the
reason `idle timeout ended`.

Expiry uses the stored role `housekeeping-changeorder-expiry` on each namespace.
An operator with `namespace:read-access` can find its grant and `grantID` by
sending `GET /api/dustpan/v1/namespaces/acme/access-review?subject=principal:prn-housekeeping-changeorder-expiry`.

With `namespace:manage-access`, the operator can revoke that grant with
`DELETE /api/server/namespaces/acme/grants/<grantID>`. After a revoke, the next
reconcile leaves the refused order and the later orders of that namespace
unchanged for that run and writes one audit entry with the outcome `denied`.
Other namespaces continue, and orders expired before a mid-run revoke stay
expired. Use the audit command below to find the refusal, and the access-review
command above to inspect the missing grant. Grant the role to
`principal:prn-housekeeping-changeorder-expiry` on the namespace again to allow
expiry to resume.

## Close a change order

`POST /api/dustpan/v1/namespaces/<namespace>/change-orders/<id>/close` with a
reason and the `version` that you read. Only an author closes a change order:
the person who created it.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -H "Idempotency-Key: rotate-keys-close-1" \
  -d '{"reason":"Not needed any more.","version":1}' \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/change-orders/cho-abcdefghijklmnopqrstuvwxyz/close"
```

The server answers `200` with the change order in the state `closed`, and an
empty `expiresAt`. The reason stays in the audit log. Do not put a secret in
the reason.

## Read the audit entries

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -H @- \
  "https://dustpan.example/api/audit/entries?organization=acme"
```

The entries of a create and of a close have the action `changeorder:author`.
The entry of a close has the reason. Automatic expiry entries have the action
`changeorder:expire` and the subject `housekeeping:changeorder-expiry`. Look for
the change-order ID in `objectID` and the outcome `success` or `denied`.

## Errors and the command that helps

| Answer | What it means | The command that helps |
| --- | --- | --- |
| `404` with `changeorder.not-found` | The change order does not exist, or you cannot read one of its units with `changeorder:read`. The answer is the same for both cases. | The command below lists your grants. Ask a namespace administrator for a role with `unit:read` on each unit, for example `viewer`. |
| `400` with `changeorder.invalid` and `units[N]` | The unit at index N does not exist in the namespace, or you cannot read it with `changeorder:read`. | The inventory list command above gives the unit IDs that you can read. |
| `403` with `access.denied` and `changeorder:author` | You can read each unit and lack `changeorder:author` on one of them. | Ask a namespace administrator for a role with `unit:run-plan`, for example `planner`. |
| `403` with `changeorder.not-author` | Only the creator can close the change order. | Ask the creator to close it. |
| `400` with `changeorder.reason-required` | The close has no reason. | Send a `reason`. |
| `409` with `changeorder.conflict` | The change order changed since you read it. | Read it again and send its `version`. |
| `409` with `changeorder.finished` | The change order is in the state `closed` or `expired`. | No command: the change order cannot change. |

To list the grants that give you an action on the namespace:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/me/access?object=acme"
```
