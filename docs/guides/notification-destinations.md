# Connect a webhook and send a test message

This guide shows how to make a notification destination in a namespace, how
to check its signature in your receiver, and how to send a test message to it.

A notification destination is a place that gets notifications of a namespace.
The server knows three kinds: an email address, a chat webhook (Slack, Microsoft
Teams, Mattermost or Matrix) and a signed webhook. The API names a destination
a `sink`. A new namespace with the name of a deleted namespace gets no sinks,
subscriptions, notifications or deliveries of the old one.

The test message goes to the destination at once. The dispatcher sends each
matching notification to the destination and records each delivery. The
signed webhook, the Slack, Mattermost, Teams and Matrix chat destinations have a
sender. The kind `email` and the other chat platforms have none yet, so you can
make and read their destinations, but a delivery to them reads `abandoned` and
the test route answers `sink.no-sender` for them. See `docs/guides/slack-notifications.md` for Slack.
See `docs/guides/chat-notifications.md` for the delivery states.

The renderer for Mattermost limits its text to 15000 bytes. It cuts a long
title, summary or field value and ends it with an ellipsis. It leaves out
links that do not fit, and it adds a line that says how many it left out. It
does not cut the whole message. Mattermost limits a post to 16383 characters by
default (its server setting `MaxPostSize`). A character is at least one byte,
so 15000 bytes stay below that limit.

The paths in this guide are under `/api/dustpan/v1/`. See
`docs/reference/notification-destinations-api.md` for every field and error.

## Before you start

| What you do | Action | Object |
| --- | --- | --- |
| Make, change, delete or test a destination | `namespace:manage-notifications` | the namespace |
| List or read a destination | `namespace:read` | the namespace |

The built-in roles `admin`, `account-administrator` and `site-administrator`
hold `namespace:manage-notifications`. The roles `viewer`, `auditor`,
`secret-viewer`, `planner`, `writer` and `maintainer` do not hold it. Each role that holds
`namespace:read` can list and read the destinations of its namespace.

Your receiver needs an `https` URL with a public host name on port 443. The
server refuses a URL that points to your own machine or to a private network,
and a URL with another port. See "Which addresses the server accepts".

## Make a signed webhook destination

`POST /api/dustpan/v1/namespaces/<namespace>/sinks` makes a destination.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"kind":"webhook","name":"Operations","target":"https://hooks.example.com/dustpan"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks
```

The answer is 201. It holds the ID of the destination, its version, and the
**signing key**:

```json
{
  "id": "snk-...",
  "namespace": "acme",
  "kind": "webhook",
  "name": "Operations",
  "target": "hooks.example.com",
  "urlSet": true,
  "createdBy": "ana",
  "version": 1,
  "signingKey": "9f2c...64 hex digits"
}
```

**Save the signing key now.** The server shows it once. No route answers it
again, and a replay of the same `Idempotency-Key` does not answer it either:
the replay answers 409 with the ID of the destination. If you lose the key,
rotate it as "Rotate the signing key" shows.

The server seals the key with the data key of the namespace. A list or a read
of the destination shows no key.

The URL of the webhook is a secret, because its path or its query can hold a
token. The server seals it with the data key of the namespace, as it does for
the signing key. It accepts the URL when you make or change the destination.
No answer shows the URL again: `target` holds only the host, and `urlSet` says
that the URL exists. A backup holds the sealed URL, never the plain URL. The
server opens the URL only when it sends. To see the URL, read it from your own
records.

The host of the URL must be an ASCII DNS name or an IP address, with an
optional port of 1 to 65535, with no leading zero. The server refuses any other
host with 400 when you make a destination, change one, or send a test. For a
name with non-ASCII letters, write its punycode form.

A destination that you made before this check keeps working: it is listed, it
gets notifications, and a backup that holds it restores. When its host fails
the check, the list shows `hostNeedsUpdate: true`, and the `target` of a
webhook shows empty. To change such a destination, give it a host that passes
the check.

## Check the signature in your receiver

Each request to a webhook has three headers:

| Header | Content |
| --- | --- |
| `Dustpan-Notification-Id` | The ID of the notification, `ntf-...` |
| `Dustpan-Timestamp` | The time of the request in Unix seconds |
| `Dustpan-Signature` | `v1=` and the hex HMAC-SHA256 of `<id>.<timestamp>.<body>`. Two such values with a comma between them while the destination has two signing keys |

The key of the HMAC is the text of the signing key, as the server answered it.
Your receiver must:

1. Compare the signature in constant time.
2. Refuse a timestamp that is more than 5 minutes from its own clock.
3. Drop a second request with the same notification ID.

Answer with a 2xx status within 10 seconds. The server stops a request after
10 seconds and sends the notification again later, with the same notification
ID, up to 15 attempts in all.

The body is JSON with the fields `schemaVersion`, `id`, `type`, `scope`,
`object`, `objectId`, `subject`, `agent`, `severity`, `summary`, `links`,
`attributes`, `dedupeKey`, `at` and `sequence`.

## Rotate the signing key

A webhook can have two signing keys while your receiver moves to the new one.
Each subscription stays active during the rotation.

1. Make your receiver ready for two signatures. While there are two keys,
   `Dustpan-Signature` has two values with a comma between them,
   `v1=<old>,v1=<new>`. The receiver must split the header at the comma and
   accept the request when one value matches its key. A receiver that compares
   the whole header refuses each message from step 3 on.

2. Read the destination and note the `id` of the old key in `signingKeys`:

   ```sh
   printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
     https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks/snk-...
   ```

3. Add the second key. Save the `signingKey` of the answer: the server shows it
   once. If you lose the answer, read the destination, delete the last key in
   `signingKeys`, and add a key again. Do not delete the first one: your receiver
   uses it.

   ```sh
   printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
     https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks/snk-.../signing-keys
   ```

4. Give your receiver the new key. Wait 30 seconds, and then delete the old key
   from the receiver. A message that the server sends at the moment of step 3
   can have only the signature of the old key, and such a request ends within
   10 seconds. If the receiver refuses it, the server does not send it again.
   Then send a test message. When the receiver accepts it, the receiver uses the new key. A
   receiver that still has the old key accepts the test too, so check that you
   deleted it.

5. Delete the old key:

   ```sh
   printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X DELETE -H @- \
     https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks/snk-.../signing-keys/itm-...
   ```

A message that the server sends at the moment of the delete can still have a
signature of the old key. Each later message has only the signature of the new
key.

A destination with `hostNeedsUpdate: true` needs a new URL first. The server
answers 422 `sink.no-url` to a change of its keys.

Each change of a key writes an audit entry and one notification
`sink.signing-key-changed`, both with the ID of the key. The server sends the
notification only through a subscription. To be told about each change, make a
subscription to `sink.*` on a second destination, for example a chat.

A restore of a backup brings back the signing keys of that backup. After a
restore, compare `signingKeys` with the keys that you use. If a deleted key is
back, rotate again.

If your receiver refuses a message with 400, 401 or 403, the server does not
send that message again. Fix the receiver, then
[redeliver the message](#send-a-delivery-again).

If someone else knows the old key, do all the steps at once: your receiver
accepts requests that this person signs until it stops using the old key.

## Send a test message

`POST /api/dustpan/v1/namespaces/<namespace>/sinks/<id>/test` sends one fixed
message to the destination.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks/snk-.../test
```

The message has the type `sink.test` and says that it is a test. No event
happened. The answer is 200 and tells you what happened:

| `class` | `delivered` | Meaning |
| --- | --- | --- |
| (none) | `true` | The receiver answered with a 2xx status. |
| `refused` | `false` | The server does not send to this address. |
| `permanent` | `false` | The receiver refused the message, for example with a 404. Check the URL and the signing key. |
| `temporary` | `false` | The message did not arrive: a timeout, a network error, or a 5xx status. Try again later. |

The `message` is a fixed text for each class. **The answer never holds the URL,
the answer of the receiver or the text of a network error.** To find out why a
test failed, look at the log of your receiver.

The test waits at most 10 seconds for the receiver. It makes one attempt and
does not retry.

The server limits the tests: one test for each destination in 10 seconds, and
10 tests for each namespace in one minute. A test over a limit answers 429. It
sends no message and writes no audit entry. The header `Retry-After` and the
field `errorArgs.retryAfterSeconds` give the wait in seconds. A new
`Idempotency-Key` does not change this.

The server also refuses to send a test when the namespace has another primary
installation, or when a failover moves the namespace during the request. It writes
the first audit entry of the test before it sends the message. If that write
fails, the server sends nothing.

## Get told about jobs

A subscription sends the notifications that match its filter to one
destination. This one selects each notification of a job:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d '{"sink":"snk-...","filter":{"types":["job.*"]}}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/subscriptions
```

The receiver gets only the jobs of the workspaces and stacks on which you have
`unit:read` and `job:read`.

The receiver then gets one signed request when a job starts, when it waits for
approval, and when it ends. To get only the notifications that ask a person to
look, for example a wait for approval or a failed job, add
`"minSeverity":"warning"` to the filter.

The body names the job and the workspace or stack. It never holds the reason
of a failure, because that text can come from a tool and can hold a secret.
To read the reason, read the job with the ID in `job.id`:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/jobs/job-...
```

A retry can deliver an older notification after a newer one. Your receiver can
put them in order with `sequence`, which grows in each namespace. See
[Job notifications](../reference/notification-destinations-api.md#job-notifications)
for each type and attribute. To find a delivery that did not arrive, read the
deliveries of the subscription as `docs/guides/chat-notifications.md` shows.

## Get told before a service token expires

The server checks the access tokens of the service principals of a namespace
each hour. A token that expires in 14 days or less gives one
`service-token.expiry-warning`, and a second one when 3 days or less are left.
A token that was already that close to its expiry when you made it gives no
warning for that level, so a token for one pipeline run gives none.
Subscribe a destination to the warnings:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d '{"sink":"snk-...","filter":{"types":["service-token.*"]}}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/subscriptions
```

The body names the token in `token.id` and `token.name`, and its service
principal in `principal.subject`. To stop the warnings, rotate the token: see
[Access tokens](access-tokens.md).

A subscription receives the warnings only while its creator has
`namespace:manage-principal-tokens` on the namespace. If the creator loses this
permission while a warning waits for delivery, the server skips that delivery.
The subscription stays active and sends its other notifications. A warning about a personal
access token never goes to a destination of a namespace. A service principal of
the installation belongs to no namespace, so its tokens give no warning.

## Connect a chat webhook

A chat destination holds the incoming webhook URL of a chat platform.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d '{"kind":"chat","platform":"slack","name":"Ops channel","url":"https://hooks.slack.com/services/T000/B000/XXXX"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks
```

The `platform` is `slack`, `teams`, `mattermost` or `matrix`. A Matrix
destination also needs an `accessToken`, the access token of the account that
posts. Its `url` is the room, with the room ID percent-encoded. The server
refuses a Matrix destination without the token with 400 `sink.access-token`,
and it refuses the field for a platform that takes no token.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d '{"kind":"chat","platform":"matrix","name":"Ops room","url":"https://matrix.example.com/_matrix/client/v3/rooms/%21room%3Aexample.com","accessToken":"<access token>"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks
```

The `accessToken` is write-only: no answer shows it. See
`docs/reference/notification-destinations-api.md` for its limits. The URL holds
the token of the webhook, so the whole URL is a secret. The server seals it.
A read of the destination shows the platform, the name and the **host** of the
URL (`hooks.slack.com`), and `"urlSet": true`. It never shows the URL. A Slack
destination accepts only the hosts of Slack and GovSlack.

To change the URL, send a `PUT` with a new `url`. The server stores the new
URL as a new secret and deletes the old one. A change of the platform is a
new destination.

## Change and delete a destination

`PUT /api/dustpan/v1/namespaces/<namespace>/sinks/<id>` changes the name, and
the `target` of a webhook or the `url` of a chat destination. Send the
`version` that you read. If another request changed the destination since,
the answer is 409 and nothing changes.

A change of the `target` of a webhook is a new URL. Send the whole URL. The
server seals it as a new secret, deletes the old URL, and keeps the signing
key. The new receiver must use the key of the destination. To give the new
receiver a new key, rotate the signing key.

`DELETE /api/dustpan/v1/namespaces/<namespace>/sinks/<id>` deletes the
destination and its secrets. The answer is 204.

## Set the URL again after an upgrade

Older versions kept the URL of a webhook as plain text in the target of the
destination, and in every backup. The upgrade deletes the plain URL. The
server cannot seal it during the upgrade, so it does not keep it. After the
upgrade, a webhook that you made with an older version has its host as the
target and no URL:

- `urlSet` is `false`. A test answers 422 `sink.no-url`, and the server sends
  nothing to the destination. Each webhook with `urlSet` `false` needs its URL
  again.
- The signing key does not change.

To set the URL, send a `PUT` with the `version` that you read and the whole
URL as `target`. Do this for each webhook destination that you made before the
upgrade. The older backups of your installation still hold the plain URL. Keep
them as secret as the URL, or delete them.

## Which addresses the server accepts

The server checks the URL when you make or change a destination, again before
a test, and again on each connection. It refuses:

- a URL that is not `https`
- a URL with user information or a fragment
- a URL with a port other than 443, unless the operator allows the port with
  `--destination-ports`
- `localhost`, and a host that is a number
- an address in a loopback, private, link-local or reserved range, for example
  `127.0.0.1`, `10.0.0.5` and `169.254.169.254`
- a host name that resolves to such an address when the server connects

The server follows no redirect. An answer with a 3xx status is a `permanent`
result.

The result of a test does not tell a host name that resolves to a refused
address from a host name that does not resolve. Both give the class
`temporary`. Only a URL that the server refuses before it looks up the name,
for example a literal private address or a port that is not allowed, gives the
class `refused`.

## Send a delivery again

`POST /api/dustpan/v1/namespaces/<namespace>/deliveries/<delivery_id>/redeliver`
makes a stopped delivery pending again. Only a delivery in `delivered`,
`abandoned` or `skipped` can be sent again, and only while its subscription is
active, sends to the destination of the delivery, and has the principal of the
delivery as `createdBy`. The audit entry of an accepted call names the
ID of the destination in the change `sink`.

Read `sinkHost` in the history first. It is the current host of the
destination, so it can be newer than the delivery. The answer of an accepted
call is 200 with the delivery, now `pending`, and the same `sinkHost`. When the
URL changes after that, the server skips the delivery. A delivery to an `email`
destination shows no `sinkHost`.

A delivery allows at most 15 manual redeliveries. The wait after each
redelivery follows the retry schedule of the server: 30 seconds after the
first, doubled for each further redelivery, up to 1 hour. The delivery resource
shows `redeliveriesRemaining`, `redeliveryLimit` and, while a redelivery is
possible, `redeliverableAt`.

A redelivery before `redeliverableAt` answers 429
`sink.delivery-too-soon`. The `Retry-After` header gives the wait in seconds,
at most 3600. A redelivery with no redeliveries left answers 409
`sink.delivery-redeliver-limit`. The server writes a denied audit entry for
each of these two refusals. Repeated refusals in one minute write one entry
with a count.

## Audit entries

Each create, change and delete writes one audit entry of the kind `change` in
the namespace. The actions are `sink:create`, `sink:update`, `sink:delete`,
`sink:add-signing-key` and `sink:delete-signing-key`.
A test that sends a message writes two entries with the action `sink:test`:
one with the reason `started` before the server sends, and one with the class
of the result in its reason, for example `class: temporary`, after it. Each
entry names the destination by its ID. It never holds the URL, the name, a
signing key or the answer of a receiver.

## The Idempotency-Key header

Each route that changes data takes the header `Idempotency-Key`. A retry with
the same key and the same body does the operation once. A test with a key does
not send a second message on a retry. See `docs/reference/inventory-api.md`
for the rules of the header.
