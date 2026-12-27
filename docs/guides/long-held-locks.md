# Get a notification when a lock is held too long

This guide shows how the server tells a team that a lock stays on a stack or a
workspace for too long, how to set the limit of a namespace, and how to get the
notification in a chat channel or a webhook.

To try the examples locally, [start a local server](local-server.md) and use
`$SERVER` in place of `https://dustpan.example.com`.

The server checks two kinds of lock:

- The lock of a tool: the lock that OpenTofu takes on a workspace, and the
  update of the Pulumi CLI that runs on a stack.
- A manual lock on a stack, a workspace, a collection or the namespace. See
  [Manual locks](manual-locks.md).

When a lock is older than the limit of its namespace, the server appends one
notification of the type `lock.held-too-long`. The default limit is 1 hour. The
server does not remove the lock. To remove it, use `tofu force-unlock`,
`pulumi cancel`, or the unlock routes of the manual locks guide.

The examples use a token in `$TOKEN`, the host `dustpan.example.com` and the
namespace `dev`.

## Identify a local OpenTofu lock

When you use a stored access token to lock a workspace through the TFE API,
the server sets the reason to `local-without-wrapper`. This replaces the reason
in the request. A script that uses the same type of token gets the same label.

Read `GET /api/v2/workspaces/{id}` to see the lock. Check `lock-holder`,
`lock-id` and `lock-reason` in the workspace attributes. If another local
caller tries to lock the workspace, the server returns HTTP 409. The detail
names the holder. For a current local lock, `errors[0].meta.lockID` gives the
lock ID. A job token cannot see that ID in the error.

Use a separate token for each client. The lock ID in the error does not give
permission to unlock. Check that the holder has stopped before you force an
unlock.

## When the notification comes

The server runs the check once each minute. One instance runs each check,
also when the installation runs several instances. A lock that is older than
the limit gets a notification at the first check after that age, so the
notification comes up to 1 minute after the limit.

Each lock gets one notification:

- A later check, or a check on another instance, adds no second notification
  for the same lock.
- A lock that is released and taken again is a new lock. Its age starts at
  zero, and it gets its own notification when it is again older than the limit.
- A manual lock on a collection or on the namespace gets one notification, not
  one for each stack or workspace that it covers.
- A stack or workspace that holds the lock of its tool and a manual lock gets
  one notification for each lock.

A change of the limit applies at the next check. A lower limit can give a
notification at once for a lock that is older than the new limit. A higher
limit does not remove a notification that the server sent.

A manual lock shows on the stacks and workspaces that it covers. A manual lock
on a collection or on the namespace that covers no stack or workspace gets no
notification.

## What the notification holds

The notification has the severity `warning`. Its object is the object of the
lock: the stack or workspace for the lock of a tool and for a manual lock on a
stack or workspace, the collection for a manual lock on a collection, and the
namespace for a manual lock on the namespace. To read the notification, a person
needs `namespace:read` on the namespace. For a lock on a stack or workspace, the
person also needs `unit:read` on it. For a manual lock on a collection, the
person also needs `collection:read` on the collection.

| Attribute | Value |
| --- | --- |
| `lock` | `tool` for the lock of a tool, `manual` for a manual lock. |
| `unit` | The stack or workspace, for the lock of a tool. For example `opentofu:dev/network`. |
| `operation` | What holds the lock of a tool: the lock reason of OpenTofu, or the update kind of the Pulumi CLI. |
| `kind` | The object kind of a manual lock: `unit`, `collection` or `namespace`. |
| `object` | The object of a manual lock. For example `dev/payments`. |
| `reason` | The reason of a manual lock. |
| `holder` | The subject of the principal that holds the lock. |
| `since` | The time when the holder took the lock, in RFC 3339. |
| `age` | The age of the lock at the check, for example `1h1m0s`. |
| `limit` | The limit of the namespace at the check, for example `1h0m0s`. |

The summary names the holder, the stack, workspace or other object, the age and
the limit.

## Set the limit of a namespace

The limit is the namespace setting `lock.heldTooLongLimit`. Its value is a
duration from `1m0s` to `720h0m0s`, for example `90m` or `2h0m0s`. The default
is `1h0m0s`. Read the effective value and its source:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/dev/settings
```

The item `lock.heldTooLongLimit` shows the value `1h0m0s` and the source
`default` until somebody sets it. Keep the `ETag` header of the answer. To set
the limit to 2 hours, send the revision in `If-Match`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -X PATCH -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H "If-Match: $ETAG" -H "Idempotency-Key: $(uuidgen)" \
  -d '{"lock.heldTooLongLimit":"2h"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/dev/settings
```

The answer is `200` and the item shows the value `2h0m0s` and the source
`database`. The change needs the action `namespace:manage-settings` and writes
an audit entry. To go back to the default, send `null` for the key.

A value outside the bounds, or a value that is not a duration, answers `400`
with the error code `settings.value-invalid`, and nothing changes. The answer
names the bounds. See [Settings](settings.md) for the other refusals.

## Get the notification

The notification goes to each subscription of the namespace whose filter
matches it. To send only this type to a destination, make a subscription with
the type in its filter:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -X POST -H @- \
  -H "Content-Type: application/json" -H "Idempotency-Key: $(uuidgen)" \
  -d '{"sink":"snk-...","filter":{"types":["lock.held-too-long"]}}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/dev/subscriptions
```

Then read the deliveries of the subscription to see each notification that the
server sent:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/dev/subscriptions/sub-.../deliveries
```

See [Connect a webhook and send a test message](notification-destinations.md)
to make a destination, and [Chat notifications](chat-notifications.md) for the
delivery states.

## When no notification comes

- The server sends no notification when the effective limit of the namespace
  does not parse, for example after a restore from another version. The check
  of that namespace fails, and the server log has a line that names the
  namespace and the setting. Set the limit again with the request above.
- A notification goes only to a subscription whose filter matches it. Read the
  subscriptions of the namespace and check the types of each filter.
- The check reads the locks that the server knows. A lock that the tool took
  on another backend is not in the server.
