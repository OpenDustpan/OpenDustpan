# Get chat messages for namespace events

This guide shows how to connect a chat channel to a namespace, how to get
each matching notification there, and how to read the state of each delivery.

A chat destination is a notification destination of the kind `chat`. The API
names it a `sink`. A subscription sends the notifications of the namespace
that match its filter to one destination of the same namespace. The server
routes each notification from the outbox, sends it to the sink, and records
the result. See `docs/guides/notification-destinations.md` for the other
kinds, and `docs/reference/notification-destinations-api.md` for every field
and error.

The paths in this guide are under `/api/dustpan/v1/`.

## Before you start

You need:

- The action `namespace:manage-notifications` to make the destination and the
  subscription. The built-in roles `admin`, `account-administrator` and
  `site-administrator` hold it.
- The action `namespace:read` to list the deliveries. Each role that holds
  `namespace:read` can list them.
- An incoming webhook URL from a chat app that you control.

## Connect the channel

`POST /api/dustpan/v1/namespaces/<namespace>/sinks` makes the destination.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d '{"kind":"chat","platform":"slack","name":"Ops channel","url":"https://hooks.slack.com/services/T000/B000/XXXX"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/sinks
```

The answer is 201. It shows the ID of the destination and `"urlSet": true`.
It never shows the URL.

## Subscribe to the events

`POST /api/dustpan/v1/namespaces/<namespace>/subscriptions` makes the
subscription.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d '{"sink":"snk-...","filter":{}}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/subscriptions
```

An empty filter selects every type and object. The subscription starts
`active`. To get only the notifications of jobs, send
`"filter":{"types":["job.*"]}`. See
[Job notifications](../reference/notification-destinations-api.md#job-notifications).

The subscription keeps the stable ID of the principal that made it, and the
server sends each message with the access of that principal. A caller with no
principal record, for example the bootstrap administrator token, cannot make a
subscription: the server answers 403. Sign in as a user first, or use an access
token of a stored principal (see `docs/guides/access-tokens.md`).

## Read the deliveries

`GET /api/dustpan/v1/namespaces/<namespace>/subscriptions/<id>/deliveries`
answers one page of the history, newest `createdAt` first.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/subscriptions/sub-.../deliveries
```

Each delivery has one of four states:

| State | Meaning |
| --- | --- |
| `delivered` | The receiver accepted the message. |
| `pending` | The message waits for its next attempt. It shows `attempts`, `nextAt` and `lastError`. |
| `abandoned` | The server stopped the delivery. It shows `lastError`. |
| `skipped` | The server did not send the message, for example because the creator of the subscription cannot read this notification. |

The `lastError` is one class: `refused`, `permanent` or `temporary`. It never
holds an address, a secret, or the text of an error.

The retry is fixed: the first retry waits 30 seconds, doubled for each
further attempt, up to 1 hour, at most 15 attempts. After 24 hours of failures
with no success, the server suspends the subscription and appends the notice
`subscription.suspended`.

## Send a stopped delivery again

Find the `abandoned` delivery in the history above. Its `sinkHost` is the host
that the message goes to now. Then send it again:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/deliveries/dlv-.../redeliver
```

The answer is 200 with the delivery, now `pending`, and its `sinkHost`. The
dispatcher then sends it. A delivery from before a
change of the destination or of the subscription never goes to a place that its
creator did not approve.
