# Notification destinations API

The paths are under `/api/dustpan/v1/namespaces/{namespace}`. The API names a
notification destination a `sink`. Every route needs a token or a console
session. The error body has the fields `code`, `message` and `errorCode`, and
the field `errorArgs` when an error has arguments.

See `docs/guides/notification-destinations.md` for the steps.

## Routes

| Route | Action | Object | Answer |
| --- | --- | --- | --- |
| `GET /sinks` | `namespace:read` | the namespace | 200, the list |
| `GET /sinks/{sink_id}` | `namespace:read` | the namespace | 200, one destination |
| `POST /sinks` | `namespace:manage-notifications` | the namespace | 201, the destination |
| `PUT /sinks/{sink_id}` | `namespace:manage-notifications` | the namespace | 200, the destination |
| `DELETE /sinks/{sink_id}` | `namespace:manage-notifications` | the namespace | 204 |
| `POST /sinks/{sink_id}/test` | `namespace:manage-notifications` | the namespace | 200, the result |
| `POST /sinks/{sink_id}/signing-keys` | `namespace:manage-notifications` | the namespace | 201, the new signing key |
| `DELETE /sinks/{sink_id}/signing-keys/{key_id}` | `namespace:manage-notifications` | the namespace | 204 |
| `GET /subscriptions` | `namespace:read` | the namespace | 200, the list |
| `GET /subscriptions/{subscription_id}` | `namespace:read` | the namespace | 200, one subscription |
| `POST /subscriptions` | `namespace:manage-notifications` | the namespace | 201, the subscription |
| `PUT /subscriptions/{subscription_id}` | `namespace:manage-notifications` | the namespace | 200, the subscription |
| `DELETE /subscriptions/{subscription_id}` | `namespace:manage-notifications` | the namespace | 204 |
| `GET /subscriptions/{subscription_id}/deliveries` | `namespace:read` | the namespace | 200, one page of the history |
| `POST /deliveries/{delivery_id}/redeliver` | `namespace:manage-notifications` | the namespace | 200 |

Each route that changes data takes the header `Idempotency-Key`. A `GET`
route with the header answers as without it. A server with no store of replay
records answers 400 `request.idempotency-key-unsupported` to a request with the
header.

A write carries the fence of the namespace. A stale fence answers 409
`namespace.fenced`. A namespace that does not exist answers 404
`namespace.not-found`.

## The destination

| Field | Content |
| --- | --- |
| `id` | `snk-...` |
| `namespace` | The namespace |
| `kind` | `webhook`, `chat` or `email` |
| `platform` | For `chat`: `slack`, `teams`, `mattermost` or `matrix`. Not in the answer for another kind. |
| `name` | 1 to 100 bytes |
| `hostNeedsUpdate` | `true` when the stored host of a `webhook` or `chat` destination fails the host check of a write. For a `webhook` destination, the destination still sends. It keeps the legacy webhook compatibility. For a `chat` destination, this field does not promise delivery. The chat sender sends only when the host of the URL passes the chat host check at send time. A URL that the chat host check rejects does not send. A change of the URL needs a host that passes the allowlist. Absent otherwise. |
| `target` | The address of an `email` destination, or the host of a `webhook` or of a `chat` webhook. The answer never holds the path or the query of a URL. |
| `urlSet` | `true` for a `webhook` or a `chat` destination that has a sealed URL item. `false` for a destination that has no URL item, and for a `webhook` that an upgrade left with no URL. It does not say that the server can open the URL. |
| `createdBy` | The subject that made the destination |
| `version` | Starts at 1 and grows by 1 with each change |
| `signingKey` | Only in the answer of the create of a `webhook`. 64 hex digits. |
| `signingKeys` | For a `webhook`: its one or two signing keys, the oldest first. Each entry has the `id` of the key and never its value. Absent otherwise. |

## Create

The body is one JSON object. The server refuses a field that it does not know.
The body has at most 64 KiB.

| Kind | Fields |
| --- | --- |
| `webhook` | `kind`, `name`, `target` (an `https` URL on port 443, or on a port that the operator allows). The host is an ASCII DNS name or an IP address, with an optional numeric port. The URL is a secret: the server seals it, and the answer shows only its host. |
| `chat` | `kind`, `platform`, `name`, `url` (the incoming webhook URL, on the same ports), and `accessToken` for a platform that needs one |
| `email` | `kind`, `name`, `target` (one address) |

The server sends the path of a chat `url` as you write it, with its encoded
bytes. A path segment that decodes to a slash, a backslash, a dot, two dots, a
question mark, a number sign or a control character answers 400
`sink.invalid`, so that the server never sends a token to another path on the
host.

`accessToken` is write-only. The server seals it like the URL as a second
secret item, and no answer, audit entry or log holds it. It has 1 to 4096
printable ASCII characters and no space. A platform that takes no access token
refuses the field, and a platform that needs one refuses a create without it.
Both answer 400 `sink.access-token`.

A field that a kind does not take, for example `url` for a `webhook`, answers
400. The answer has the header `Cache-Control: no-store` and the header
`Location`.

The answer of the create of a `webhook` holds the signing key. A replay of the
same `Idempotency-Key` answers 409 `request.idempotency-key-replayed-secret`
with the ID of the destination.

The operator sets the ports besides 443 with `--destination-ports`
(`DUSTPAN_DESTINATION_PORTS`). The server checks the port when a person makes
or changes a destination, before each test, and in the sender. A URL on another
port answers 400 `sink.invalid`.

## Change

The body has `version` and `name`, and may have `target` (a `webhook` or an
`email` destination), or `url` and `accessToken` (a `chat` destination). A
`target` of a `webhook`, a `url` and an `accessToken` are new secrets under a
new reference. A new `url` keeps the access token, and a new `accessToken`
keeps the URL. The signing keys of a
`webhook` keep their references. The kind and the platform of a destination do not
change. A `version` that is not the stored version answers 409 `sink.conflict`.

## Signing keys

A `webhook` has one or two signing keys. With two keys, each request has one
signature of each key, so a receiver that knows one of them accepts it. A
request that started before the second key can arrive up to 10 seconds later
with only the signature of the first key.

`POST /sinks/{sink_id}/signing-keys` takes no body and makes the second key. The
answer has the `id` of the key and `signingKey`, 64 hex digits. No other answer
holds the value. A replay of the same `Idempotency-Key` answers 409
`request.idempotency-key-replayed-secret` with the ID of the key. A third key
answers 409 `sink.signing-key-limit`.

`DELETE /sinks/{sink_id}/signing-keys/{key_id}` deletes one key and its secret.
The only key of a destination stays: the answer is 409 `sink.signing-key-last`.

Both routes add 1 to the `version` of the destination. A change of the
destination at the same time answers 409 `sink.conflict`: send the request
again. The subscriptions of the destination stay `active`, and the `pending`
deliveries stay `pending`, because the messages go to the same place. An
`email` or a `chat` destination has no signing keys and answers 422
`sink.no-signing-keys`. A webhook with `hostNeedsUpdate` answers 422
`sink.no-url`: set a new URL first.

## Test

The server sends one fixed message with the type `sink.test` through the sender
of the kind of the destination. The answer:

| Field | Content |
| --- | --- |
| `delivered` | `true` when the receiver accepted the message |
| `class` | Not set for a delivered message. Else `refused`, `permanent` or `temporary`. |
| `message` | A fixed text for the class |

The answer never holds the URL, the answer of the receiver or the text of an
error. A destination of a kind or a chat platform with no sender answers 422
`sink.no-sender`. The platform `slack` has a sender. The host of a `slack`
destination is `hooks.slack.com` or `hooks.slack-gov.com`, and any other host
answers 400 `sink.platform-host` when you make or change the destination. The
platform `mattermost` has a sender. Its host is any host that the outbound
rules allow, because you host the server. The platform `teams` has a sender for
the webhook URL of a Workflows flow. Its host is one or more names before
`logic.azure.com` or `api.powerplatform.com` (or a Microsoft cloud for
government or China domain from the Power Automate list), with no port or with
the port 443. The flow answers 202 when it got the card. That answer does not
prove that Teams showed the card. The platform `matrix` has a sender. Its `url`
is the room, `https://<homeserver>/_matrix/client/v3/rooms/<room ID>` with the
room ID percent-encoded (`!` is `%21` and `:` is `%3A`). The server sends the
room in that form and then adds `/send/m.room.message/<notification ID>`. The
`accessToken` is the access token of the account that posts. The host is any
host that the outbound rules allow. A destination whose sealed URL is missing,
does not open, or has another host than the `target` answers 422 `sink.no-url`,
and the server sends nothing. Set the URL again with a change. See
`docs/guides/slack-notifications.md` for the message.

A name that resolves to an address that the outbound rules refuse gives the
class `temporary`, the same as a name that does not resolve. The class
`refused` is for a URL that the rules refuse before any lookup.

### Limits of a test

| Limit | Value |
| --- | --- |
| One destination | 1 test in 10 seconds |
| One namespace | 10 tests in 1 minute |

A test over a limit answers 429 `sink.test-rate-limited` with the header
`Retry-After` (whole seconds) and `errorArgs.retryAfterSeconds`. The server
sends no message and writes no audit entry. A test of a destination whose
address the rules refuse counts against the limits too. The limits count in
the database, so they hold for all server instances of one installation. Each
limit uses fixed windows, and a refused test counts in its window too.
The windows start at fixed times, so two adjacent windows can permit two tests
of one destination and twenty tests of one namespace in a short interval: ten
tests at the end of one minute window and ten at the start of the next.

When the server cannot read or write the count, it sends no message and
answers 503 `sink.test-limit-unavailable`. A test that the server cannot count
would be a test without a limit. When the database does not answer, the server
returns 503 `namespace.unavailable` with the header `Retry-After` (5 seconds),
also when the counter of the test limit wraps that error.

The server sends the message only after these steps: this installation is the primary
installation of the namespace, the limits take the test, the address passes the outbound rules,
and the first audit entry is written under the fence of the namespace. A
namespace of another installation answers 421 `namespace.not-home`. A moved fence
answers 409 `namespace.fenced`.

## Subscriptions

A subscription sends the notifications of the namespace that match its filter
to one destination of the same namespace. A list, a read and the history of
deliveries need `namespace:read`. A create, a change, a delete and a redelivery
need `namespace:manage-notifications`.

| Field | Content |
| --- | --- |
| `id` | `sub-...` |
| `namespace` | The namespace |
| `sink` | The ID of the destination. It is a destination of the same namespace. |
| `filter.types` | Notification types. An entry that ends in `.*` selects a family of types. An empty list selects every type. At most 50 entries. The type `lock.held-too-long` reports a lock that stays on a stack or workspace past the limit of its namespace, see [Long-held locks](../guides/long-held-locks.md). |
| `filter.objects` | Object entries. Each entry is an object with `kind` and `id`. `{"kind":"unit","id":"ws-..."}` names one workspace or stack by its stable ID. `{"kind":"collection","id":"col-..."}` names one collection by its stable ID. `{"kind":"settings"}` names the notices about the destinations and the subscriptions of the namespace. At most 50 entries. |
| `filter.tools` | Tools: `opentofu`, `pulumi` or both. A tool selects the notifications of each workspace or stack of that tool. At most 50 entries. |
| `filter.minSeverity` | `info`, `warning` or `critical`. The answer shows `info` for a filter with no severity. |

A notification matches the objects of a filter when one object entry or one
tool selects it. Empty `objects` and `tools` select every object. A filter
names a workspace, a stack or a collection only by its stable ID, never by its
name:

- A rename keeps the entry. The answer shows the current name in `reference`.
- A workspace, a stack or a collection that someone deletes and makes again
  with the same name has a new ID. The old entry does not select it.
- A collection entry selects each workspace and stack that is in the
  collection when the server sends the notification.

Each object entry of an answer has `kind`, `id`, `reference` and `missing`.
`reference` is the current reference, for example `opentofu:shop/network` or
`shop/core`, and is a label only. `missing` is `true` when the namespace no
longer holds the workspace, the stack or the collection. Such an entry
selects nothing. An answer shows `reference` only when the caller can read
the workspace or the stack (`unit:read`), or the collection
(`collection:read`). For any other entry, `reference` is absent. Read the stable ID of a workspace or a stack from the
[inventory API](inventory-api.md) (`unitID`), and the ID of a collection from the
collection answers of the same API (`id`).
| `state` | `active` or `suspended`. A suspended subscription sends nothing. |
| `reason` | Why the subscription sends nothing. Absent for an active subscription. |
| `createdBy` | The subject of the last create or change. The server checks the access of this subject when a notification arrives and before each attempt. |
| `version` | Starts at 1 and grows by 1 with each change |

The server suspends a subscription, and `reason` says why, in these cases:

- Its creator lost `namespace:read` or `namespace:manage-notifications` on the
  namespace. The server sees this when the next notification of the namespace
  arrives, or before an attempt of a pending delivery.
- Its deliveries failed for 24 hours with no success.
- Somebody changed the URL or the address of its destination, or the access token
  of a `chat` destination. A change of only the signing keys suspends nothing.
- The namespace has an IP allowlist, and a delivery was pending. See
  [IP allowlists](../guides/ip-allowlists.md).

### Job notifications

The server records each notification in the transaction that changes the
state of the job or opens the hold. A change that the server rolls back
has no notification.

| Type | Severity | When |
| --- | --- | --- |
| `job.started` | `info` | A runner starts the first phase of the job. A later phase, or another runner that takes over, sends no second one. |
| `job.awaiting-approval` | `warning` | The job waits for an approval. A job that waits again, for example after a new plan, sends a new one. |
| `job.succeeded` | `info` | The job ended with success. |
| `job.failed` | `warning` | The job failed. |
| `job.canceled` | `info` | A person or the server canceled the job. |
| `job.rejected` | `warning` | An approver rejected the job, or a person closed its review request without a merge. |
| `job.expired` | `warning` | The job waited longer than its limit for an approval, a dispatch or the state version. |
| `job.blocked` | `warning` | The server refused the claim of the job because it overlaps an accepted claim. |
| `job.end-not-confirmed` | `critical` | The server opens a [change hold](../guides/runners.md#a-change-with-no-proof-of-completion) on the stack or workspace. |

The creator of the subscription needs `namespace:read` on the namespace, and
`unit:read` and `job:read` on the workspace or stack. The server checks them
when it selects the subscriptions and before each attempt. If one is missing,
the server does not send the notification and records the refusal in the audit
log. A refusal before an attempt gives the delivery the state `skipped`, and the
subscription stays active.

`object` is the reference of the workspace or stack, and `objectId` is its
stable ID. `subject` is the subject that caused the change, for example the
person who canceled the job, or `@server` when the server did.

The attributes of `job.end-not-confirmed` are `job.id`, `job.phase` (the phase
number) and `hold.reason` (the code of the opening, for example `restored`).
The hold can outlast the job. Check the process and its effects before you
release the hold.

The other job notifications have these attributes:

| Attribute | Content |
| --- | --- |
| `job.id` | The ID of the job |
| `job.operation` | The operation of the job, for example `plan` |
| `job.state` | The state that the job entered |
| `job.started-by` | The subject that started the job |
| `job.purpose` | The purpose of the job. Absent when the job has none. |
| `job.agent` | The AI agent that started the job. Absent when a person or a service did. |

A notification of a job never holds the reason of its state, a log, a plan or
the text of a tool. Read the job for the reason.

The jobs API starts plans of OpenTofu workspaces only, and a plan gets no
approval gate. So no job that a person starts through the API sends
`job.awaiting-approval` or `job.rejected` today.

A cancel of a job whose stored record is damaged sends no notification,
because the server cannot read which workspace or stack the job is for. The
audit log holds the cancel.

### Signing key changes

`sink.signing-key-changed` says that a person added a signing key to a webhook
or deleted one. `object` is `notifications:<namespace>`, `objectId` is the ID of
the destination and `subject` is the person. The attribute `sink` has the ID of
the destination, `signing-key.added` the ID of a new key and
`signing-key.deleted` the ID of a deleted key. No attribute has the value of a
key. The creator of a subscription needs `namespace:read` and
`namespace:manage-notifications` to receive it. The server sends it only through
a subscription.

### Service token warnings

`service-token.expiry-warning` says that an access token of a service principal
of the namespace expires soon. The hourly check writes one for each token,
level and expiry time. `object` is the namespace, `objectId` is its ID and
`subject` is `@server`. The attributes are:

| Attribute | Content |
| --- | --- |
| `token.id` | The ID of the token |
| `token.name` | The name of the token. Empty when the name contains the prefix of a token secret |
| `token.expires-at` | The expiry time in RFC 3339 |
| `level` | `soon` at 14 days or less, with the severity `warning`. `imminent` at 3 days or less, with the severity `critical` |
| `principal.id` | The ID of the service principal |
| `principal.subject` | The subject of the service principal. Empty when it contains the prefix of a token secret |

The creator of a subscription needs `namespace:read` and
`namespace:manage-principal-tokens` on the namespace to receive it. The check
skips a token that is revoked, disabled or replaced by a rotation, and the
tokens of a disabled service principal. It skips a level that the token already
had when a person or a pipeline made it. It skips the tokens that a client gets
by an exchange. The primary installation of the namespace sends the warning.

### Personal token warnings

The server reserves `token.expiry-warning` for the owner of a personal access
token. No subscription receives this type, even with an empty filter.
The server outbox records the token ID, name, expiry time and level.
The level `soon` has severity `warning`. The level `imminent` has severity
`critical`. Personal email delivery is unavailable.

### Warning about the last site administrator

The server records `site-administrator.last-expiring` in its outbox before a
temporary administrator expires, when no other site administrator can sign in
after that. It has the severity `critical` and belongs to the installation. The attributes are
`principal.id` and `expires-at`. The server records one for each expiry. The
server does not send it, because an installation has no destinations. The server
log and the audit log hold the same warning.

### Create a subscription

The body has `sink`, and may have `filter` with the fields `types`, `objects`,
`tools` and `minSeverity`. The subscription starts `active`. The answer has the
header `Location`.

```json
{
  "sink": "snk-...",
  "filter": {
    "types": ["job.*"],
    "objects": [{"kind": "unit", "id": "ws-..."}, {"kind": "collection", "id": "col-..."}],
    "tools": ["pulumi"],
    "minSeverity": "warning"
  }
}
```

A `sink` that the namespace does not hold answers 422
`sink.subscription-sink-not-found`. The answer is the same for an unknown
destination and for a destination of another namespace.

An object entry that is a text, such as `opentofu:shop/network` or the pattern
`opentofu:shop/*`, answers 400 `sink.subscription-invalid`. Name the workspace
or the stack by its ID, or use `tools` to select each workspace or stack of a
tool. An ID that the namespace does not hold answers 404
`sink.subscription-object-not-found`. To name a workspace or a stack, the
caller needs `unit:read` on it. To name a collection, the caller needs
`collection:read` on it. An ID that the caller cannot read answers the same
404. The answer is the same for an unknown ID, for an ID of another namespace
and for an ID that the caller cannot read, and the server writes a denied entry
to the audit log.

### Change a subscription

The body has `version`, `sink`, `state` and may have `filter`. A change replaces
the whole subscription. A `filter` that you leave out becomes the filter that
selects everything. `state` is `active` or `suspended`. A change to `active`
resumes a subscription that the server or a person suspended. The change sets
`createdBy` to the subject of the request, so the server checks the access of
that subject from then on. A `version` that is not the stored version answers
409 `sink.subscription-conflict`.

A change of the URL or the address of a destination, or of the access token of a
`chat` destination, suspends its active subscriptions with the reason `the
destination of the sink changed`. A person resumes them with this route. A change of only
the signing keys suspends nothing.

### Delete a subscription

A delete deletes the subscription and its pending deliveries. The other
deliveries stay in the history.

## Deliveries

Use `dedupeKey` within each scope to detect a repeated notification. A restore
can deliver a stored notification again. A replay of a break-glass disable,
including a disable at expiry, can create a new notification ID with the
original dedupe key.
The attributes `restore.id` and `journal.id` identify the restore operation and
the revocation entry of a replayed notice.
A sink dedupes `break-glass.deleted` on `dedupeKey` too, as for
`break-glass.disabled`. A restore never replays a delete.

`GET /subscriptions/{subscription_id}/deliveries` answers one page of the
deliveries of the subscription, newest `createdAt` first. The query parameters:

| Parameter | Content |
| --- | --- |
| `pageSize` | 1 to 200. The default is 50. |
| `pageToken` | The `nextPageToken` of the page before, for the same subscription |

The answer has `deliveries` and `nextPageToken`. `nextPageToken` is empty on the
last page. The history reaches back at most 1000 deliveries, and the server
enforces that count. A page that would go past it ends there and has no next
page. A token names the last delivery of the page before. The next page starts
after the delivery with that `createdAt` and ID. No attempt changes `createdAt`,
so a page never skips or repeats a delivery, also when a retry changes `nextAt`
between two pages. A delivery that the server makes after the first page is
newer than the token, so only a new first page shows it. A token for another
subscription answers 400 `request.page-token-invalid`.

| Field | Content |
| --- | --- |
| `id` | `dlv-...` |
| `notification` | The ID of the notification |
| `subscription` | The ID of the subscription |
| `sink` | The ID of the destination |
| `contact` | Only for a delivery to the personal contact of a person. The answer of a redelivery never holds it |
| `principal` | The subject whose access decides the delivery |
| `state` | `pending`, `delivered`, `abandoned` or `skipped` |
| `attempts` | The number of attempts |
| `createdAt` | When the server made the delivery. It does not change. |
| `nextAt` | When the next attempt is due |
| `lastError` | `refused`, `permanent` or `temporary`. Absent when the last attempt did not fail. |
| `deliveredAt` | When the receiver accepted the delivery, or when the server skipped it. Absent before that |
| `redeliverableAt` | When a stopped delivery can be sent again. Absent for a pending delivery and when no redeliveries remain |
| `sinkHost` | The current host of a `webhook` or `chat` destination. Only for a delivery with `redeliverableAt`, and in the answer of a redelivery. Absent when the destination is gone or its stored record is not valid |
| `redeliveryLimit` | The largest number of manual redeliveries of a delivery: 15 |
| `redeliveriesRemaining` | The number of manual redeliveries that the delivery has left |
| `version` | The version of the delivery row |

A delivery holds no secret and no text of an error. `sinkHost` is only the host, and
no other part of the URL.

### Send a delivery again

`POST /deliveries/{delivery_id}/redeliver` makes a delivery that stopped
(`delivered`, `abandoned` or `skipped`) pending again, with no attempts. The
dispatcher then sends it. The body of the request is empty. The answer is 200
with the delivery and its `sinkHost`. A delivery can be sent again
only while its subscription exists, is `active`, sends to the destination of
the delivery, and has the `principal` of the delivery as `createdBy`. A
delivery from before a change of the destination or of the subscription never
goes to a place that its creator did not approve. A delivery that is pending, or that fails these
conditions, answers 409 `sink.delivery-not-redeliverable`. An unknown delivery,
and a delivery of another namespace, answer 404 `sink.delivery-not-found`.

A delivery allows at most 15 manual redeliveries. The wait after each
redelivery follows the retry schedule: 30 seconds after the first, doubled for
each further redelivery, up to 1 hour. A redelivery before `redeliverableAt`
answers 429 `sink.delivery-too-soon`, and its `Retry-After` header gives the
wait in seconds, at most 3600. A redelivery with no redeliveries left answers
409 `sink.delivery-redeliver-limit`. The server records each of these two
refusals through the denial limiter. The server writes a denied audit entry
for each refusal. Repeated refusals in a window of 1 minute write one entry,
and the count of the repeats is in the next entry of that key
([Audit log](../guides/audit-log.md#the-limit-on-repeated-denials)).

## Error codes

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `sink.invalid` | A field is not valid, or the outbound address rules refuse the URL or its port |
| 400 | `sink.access-token` | The platform takes no access token, needs one and got none, or the token is not valid |
| 400 | `sink.platform-host` | The host of the chat URL is not a webhook host of the platform |
| 400 | `request.body-invalid` | The body is not one JSON object with known fields |
| 403 | `access.denied`, `access.ip-not-allowed`, `session.csrf`, `session.other-site` | See the error codes of a 403 answer |
| 400 | `sink.subscription-invalid` | A field of a subscription is not valid: the sink, the state or the filter |
| 400 | `request.invalid-query` | `pageSize` is not a number from 1 to 200 |
| 400 | `request.page-token-invalid` | `pageToken` does not belong to this subscription |
| 404 | `sink.not-found` | No destination with this ID in the namespace |
| 404 | `sink.subscription-not-found` | No subscription with this ID in the namespace |
| 404 | `sink.subscription-object-not-found` | An object entry names a workspace, a stack or a collection that the namespace does not hold or that the caller cannot read |
| 404 | `sink.delivery-not-found` | No delivery with this ID in the namespace |
| 409 | `sink.subscription-conflict` | The subscription changed since you read it |
| 409 | `sink.delivery-not-redeliverable` | The delivery is pending, or its subscription does not send it now |
| 409 | `sink.delivery-redeliver-limit` | The delivery has no redeliveries left |
| 429 | `sink.delivery-too-soon` | The delivery stopped too recently. Wait for `Retry-After` seconds |
| 422 | `sink.subscription-sink-not-found` | The namespace holds no destination with the ID in `sink` |
| 409 | `sink.conflict` | The destination changed since you read it, or during the request |
| 409 | `sink.signing-key-limit` | The destination has two signing keys. Delete one first |
| 409 | `sink.signing-key-last` | The signing key is the only one of the destination. Add a new one first |
| 404 | `sink.signing-key-not-found` | The destination has no signing key with the ID |
| 422 | `sink.no-signing-keys` | Only a `webhook` has signing keys |
| 409 | `namespace.fenced` | A failover moved the namespace during the request |
| 421 | `namespace.not-home` | The namespace has another primary installation |
| 429 | `sink.test-rate-limited` | A limit of the test route refuses the test |
| 503 | `sink.test-limit-unavailable` | The server cannot count the tests, so it refuses the test |
| 422 | `sink.no-sender` | The server has no sender for the kind or the chat platform of the destination |
| 422 | `sink.no-url` | The server cannot use the sealed URL of the destination: set the URL again |

The text of a `sink.*` error is fixed. It never holds a part of the request.

## Audit entries

| Action | When |
| --- | --- |
| `sink:create` | A create |
| `sink:update` | A change |
| `sink:delete` | A delete |
| `sink:add-signing-key` | A new signing key. The reason names the key by its ID. |
| `sink:delete-signing-key` | A delete of a signing key. The reason names the key by its ID. |
| `subscription:create` | A create of a subscription |
| `subscription:update` | A change of a subscription, a suspend and a resume included |
| `subscription:delete` | A delete of a subscription |
| `delivery:redeliver` | A redelivery |
| `sink:test` | A test. The reason `started` marks the entry before the send. The next entry has the class of the result, and its outcome is `failure` when the message was not delivered. |

The entry has the object `<namespace>` and the ID of the destination, the
subscription or the delivery. It holds no URL, name, filter or secret. A replay
of a request with the same `Idempotency-Key` writes no second entry.
