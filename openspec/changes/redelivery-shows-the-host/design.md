## Context

The store keeps the host of a `webhook` or `chat` destination in `Sink.Target`. A delivery holds the stable ID of its destination.

## Decisions

1. **The handler adds the host, and the store does not copy it.** A copy on the delivery row could differ from the destination. The handler reads the destinations of the namespace once for each page.
2. **One function decides which destination has a host.** `sinkHost` in the handler returns `Target` for the kinds `webhook` and `chat`, and nothing for each other kind. A new kind shows no host until a person adds it there.
3. **`Redeliver` returns the stored delivery.** The answer then comes from the row of the same transaction. The handler does not have to find the delivery again.
4. **A failed read of the destination after an accepted redelivery is not an error.** The delivery is pending already. An error would make the caller send it again. The answer then has no `sinkHost`, and the server logs the failure. In the history, a failed read answers the error, because nothing changed yet.

A structure that makes a leak impossible: `Sink.Target` never holds the URL, and the handler gets no sealed value. So no added check is needed.

## Contract

```go
// pkg/notify, Deliveries
Redeliver(ctx context.Context, id string, now time.Time, fence namespace.Fence, e audit.Entry) (Delivery, error)
```

The errors stay: `ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrTooSoon`, `ErrRedeliverLimit`, `namespace.ErrFenced`, `namespace.ErrNotFound`. The returned delivery is `pending`, with no attempts, and with one more manual redelivery.

`GET /api/dustpan/v1/namespaces/{namespace}/subscriptions/{subscription_id}/deliveries` (`namespace:read`): each delivery with `redeliverableAt` also has `sinkHost` when its destination exists and is a `webhook` or a `chat` destination:

```json
{"id": "dlv-1", "sink": "snk-1", "sinkHost": "hooks.example.com", "redeliverableAt": "2026-12-26T10:00:00Z"}
```

`POST /api/dustpan/v1/namespaces/{namespace}/deliveries/{delivery_id}/redeliver` (`namespace:manage-notifications`): 200 with the delivery document, `state` `pending` and the same `sinkHost`. The error codes stay.
