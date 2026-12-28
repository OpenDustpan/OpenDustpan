## Context

The store keeps the host of a `webhook` or `chat` destination in `Sink.Target`. A delivery holds the stable ID of its destination.

## Decisions

1. **The host is read, and the delivery row holds no copy of it.** A copy could differ from the destination. For the history, the handler reads the destinations of the namespace once for each page that needs them.
2. **One function decides which destination has a host.** `sinkHost` in the handler returns `Target` for the kinds `webhook` and `chat`, and nothing for each other kind. A new kind shows no host until a person adds it there.
3. **`Redeliver` returns the stored delivery and its destination.** Both come from the transaction of the write. A later change of the URL skips the pending delivery, so the message goes to the host of the answer or to no host. The replay of an `Idempotency-Key` stores the answer in the same transaction.
4. **A failed read fails the request.** In a redelivery the write rolls back, so a second call is safe. In the history, a missing host would say that the destination is gone. A destination that is gone or fails its checks refuses no redelivery: the attempt stops the delivery and records why, as before.

A structure that makes a leak impossible: `Sink.Target` never holds the URL, and the handler gets no sealed value. So no added check is needed.

## Contract

```go
// pkg/notify, Deliveries
Redeliver(ctx context.Context, id string, now time.Time, fence namespace.Fence, e audit.Entry) (Delivery, Sink, error)
```

The errors stay: `ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrTooSoon`, `ErrRedeliverLimit`, `namespace.ErrFenced`, `namespace.ErrNotFound`. The `Sink` is the zero value when the destination is gone, and for a delivery to a contact. The delivery is `pending`, with no attempts, and with one more manual redelivery.

`GET /api/dustpan/v1/namespaces/{namespace}/subscriptions/{subscription_id}/deliveries` (`namespace:read`): each delivery with `redeliverableAt` also has `sinkHost` when its destination exists and is a `webhook` or a `chat` destination:

```json
{"id": "dlv-1", "sink": "snk-1", "sinkHost": "hooks.example.com", "redeliverableAt": "2026-12-26T10:00:00Z"}
```

`POST /api/dustpan/v1/namespaces/{namespace}/deliveries/{delivery_id}/redeliver` (`namespace:manage-notifications`): 200 with the delivery document, `state` `pending` and the same `sinkHost`. The error codes stay.
