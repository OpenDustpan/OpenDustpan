# Change order API

A change order is one record for a change to many stacks and workspaces of one
namespace. The change order API lets a person create, list, read and close a
change order. The guide `docs/guides/change-orders.md` shows how to use it.

A change order stays in the state `planning`. The server starts no plan job for
it yet.

## Paths

The paths of the API start with `/api/dustpan/v1`. Each path in this page is
relative to that prefix. The caller signs in as for the other APIs, with an
access token or a console session.

| Method and path | Actions | Answer |
| --- | --- | --- |
| `POST /namespaces/{namespace}/change-orders` | `namespace:read` on the namespace, `changeorder:read` and then `changeorder:author` on each unit of the body | The change order, with status 201 |
| `GET /namespaces/{namespace}/change-orders` | `namespace:read` on the namespace. The list keeps a change order only when the caller holds `changeorder:read` on each of its units | One page of change orders, with status 200 |
| `GET /namespaces/{namespace}/change-orders/{id}` | `namespace:read` on the namespace, and `changeorder:read` on each unit | The change order and its `ETag`, with status 200 |
| `POST /namespaces/{namespace}/change-orders/{id}/close` | `namespace:read` on the namespace, `changeorder:read` and `changeorder:author` on each unit, and an author of the change order | The change order, with status 200 |

Each built-in role that holds `unit:read` also holds `changeorder:read`. Each
built-in role that holds `unit:run-plan` also holds `changeorder:author`.

A caller who cannot read each unit of a change order gets the same 404 as for a
change order that does not exist. A create answers a unit that the caller cannot
read with the same 400 as for a unit ID that does not exist. A caller who can
read each unit and lacks `changeorder:author` on one of them gets 403. The
message names the action.

The create and the close take the header `Idempotency-Key`. A second request
with the same key and the same body gets the first answer and the header
`Idempotent-Replayed: true`. The server stores one change order.

## Create

The body is one JSON object of at most 64 KiB. A field that is not in the table
fails the request with 400 and the code `changeorder.invalid`.

| Field | Content |
| --- | --- |
| `title` | 1 to 200 characters, with no control or hidden character. |
| `description` | Optional. At most 16 KiB of Markdown. The audit log never holds it. |
| `units` | 1 to 100 unit IDs of stacks and workspaces of the namespace, each one time. The inventory API gives the unit ID of each unit in the field `unitID`. |

A namespace has at most 1,000 open change orders. A unit is in at most 16 open
change orders. A create above a limit gets 422 with `changeorder.limit`.

## List

| Query | Content |
| --- | --- |
| `state` | Optional and repeated. Keeps the change orders in one of these states. |
| `unit` | Optional. Keeps the change orders that hold the unit with this unit ID. |
| `author` | Optional. Keeps the change orders with an author of this principal ID. |
| `pageSize` | Optional. 1 to 100. The default is 50. |
| `pageToken` | Optional. The `nextPageToken` of the page before. |

The answer has these fields:

| Field | Content |
| --- | --- |
| `changeOrders` | The change orders of the page that the caller can read on each unit. |
| `nextPageToken` | The token of the next page, or empty on the last page. |
| `leftOut` | The count of change orders of the page that the caller cannot read. |

A page can hold fewer change orders than `pageSize`, also none, when the server
left some out. Read the next page with `nextPageToken`. A `unit` filter on a unit
that the caller cannot read gives no change order, `leftOut` 0 and no next page.

When an access limit exists, also in another namespace, the list leaves out a change
order of a unit that a purge removed. The server cannot check the limits for such a unit. It counts
the change order in `leftOut` and writes a warning with its ID to the log.

A unit that the caller can read only through a grant on a collection is left
out of a list. Read the change order with its ID, or ask for a grant on the
unit or the namespace.

## Close

| Field | Content |
| --- | --- |
| `reason` | 1 to 500 characters on one line, with no control or hidden character. The audit log keeps it. Do not put a secret in it. |
| `version` | The `version` of the change order that you read. |

Only an author closes a change order. The creator is the only author. A close of
a change order that changed since you read it gets 409 with
`changeorder.conflict`.

## The change order

| Field | Content |
| --- | --- |
| `id` | The ID of the change order, for example `cho-` and 26 characters. |
| `namespace` | The namespace. |
| `title` | The title. |
| `description` | The description. |
| `state` | `planning`, `plan-failed`, `in-review`, `approved`, `applying`, `partially-applied`, `applied`, `closed` or `expired`. |
| `version` | The version. Each write adds 1. |
| `creator` | The `principalID` and the `subject` of the person who created it. |
| `authors` | The authors, in the same form. |
| `revision` | The current revision: its `number` and its `units`, each with `unitID`, `tool` and `name`. |
| `closure` | Only for a closed change order: `by`, `reason` and `at`. |
| `createdAt`, `updatedAt` | The time of the create and of the last write, in RFC 3339, UTC. |
| `idleTimeoutSeconds` | The effective idle timeout: 2592000, which is 30 days. |
| `expiresAt` | The end of the idle timeout: `updatedAt` plus the idle timeout. It is empty for a closed, applied or expired change order. |

## Expiry

The durable schedule `changeorder.reconcile` runs each hour. It ends a
nonterminal change order `expired` when its last write was 30 days ago, increments
its version, and empties `expiresAt`. An `applying` order stays `applying`, and
a newer write moves the idle timeout. The store checks the current order again
in the expiry transaction, so a write after the reconcile listed the order
prevents a stale expiry.

Expiry runs as `housekeeping:changeorder-expiry` with the stored namespace role
`housekeeping-changeorder-expiry`. The server checks `changeorder:expire`
immediately before each order write. A revoked grant or an authorization error
leaves the refused order and the later orders of that namespace unchanged for
the rest of that run and writes one `denied` entry. Other namespaces continue,
and orders expired before a mid-run revoke stay expired.

## Audit entries

Each create and close writes one audit entry in the transaction of its
write. The action is `changeorder:author` and the object is the namespace.

| Write | Subject | Changes |
| --- | --- | --- |
| Create | The caller | `changeOrder`, `revision`, `title`, and `unit.000`, `unit.001` and on, one for each unit in the order of the units, with the unit ID and the unit reference |
| Close | The caller | `changeOrder` and `revision`. The reason is in the field `reason` |
| Expire | `housekeeping:changeorder-expiry` | `changeOrder`, `revision`, and `idleDays`. The reason is `idle timeout ended` |

An expiry entry has the change-order ID as `objectID`. A refused expiry check
has the outcome `denied`, the same subject, action, object, and object ID, and
a fixed reason that does not include driver error text.

Each refusal writes one audit entry with the outcome `denied`, the action and
the object.

## Errors

The error codes are in `docs/reference/tool-neutral-error-codes.md`.
