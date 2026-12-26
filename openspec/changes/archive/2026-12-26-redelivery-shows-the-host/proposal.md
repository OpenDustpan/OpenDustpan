---
version: 1
---

Issue: #6276.

## Why

**Persona: namespace administrator.** As a namespace administrator I want to see where a stopped delivery goes before I send it again. A delivery can go to a URL that is newer than the delivery: the URL of its destination changed, and the creator of the subscription approved the new one.

The user path:

1. **API.** The administrator reads `GET /subscriptions/{subscription_id}/deliveries`. Each delivery that can be sent again shows `sinkHost`, the current host of its destination.
2. **API.** The administrator calls `POST /deliveries/{delivery_id}/redeliver`. The answer is the delivery, now `pending`, with the same `sinkHost`.
3. **Docs.** `docs/guides/notification-destinations.md`, section "Send a delivery again", tells to read `sinkHost` first.
4. **Console.** The console shows the host next to the action. That is a change of the console repository and comes after this one.

There is no new error. The errors of the two routes stay as they are.

Evidence:

- A delivery names its destination only by its ID. Proof: (read only) `internal/api/notifications/subscriptions.go`, `deliveryDocument` has `sink` and no host.
- The answer of a redelivery has no body. Proof: (read only) `internal/api/notifications/subscriptions.go`, `redeliver` sends `deletedAnswer`, which is 204.

## What Changes

- A delivery document gets the optional field `sinkHost`.
- `POST /deliveries/{delivery_id}/redeliver` answers 200 with the delivery, and no longer 204 with no body.
- `notify.Deliveries.Redeliver` returns the delivery that it stored and its destination.

Out of scope: the console, a preview route, and the host of a delivery that cannot be sent again. The server does not store the host that an old message went to, so the current host next to an old delivery would be wrong.

## Usability

- The person sees the host in the list that they read already, with no second request.
- An `email` destination has an address and no host. Its deliveries show no `sinkHost`. The person reads the address in the destination.

## ADR check

- ADR 149 decision 13 (not owner-tagged): "`Deliveries.Redeliver` sends it again (else `ErrConflict`), only while these three conditions are true". The conditions stay. Changed by: ADR 210 (paths and action names) and ADR 444 (decision 12). Neither changes decision 13.
- ADR 210 decision 6 (owner): each mutating route takes an `Idempotency-Key`. The route takes it already. The replay answers the stored body.
- ADR 73: until 1.0, a change can break an API that is not tool-compatible. Current rule: this ADR, with ADR 322. The change of 204 to 200 uses it.

Conflict: none.

## Open questions

Open questions: none

Considered:

- **Who sees the host?** The history needs `namespace:read`. `GET /sinks/{sink_id}` needs the same action and shows the same host as `target`. So the field shows nothing new to a reader.
- **Can the full URL leak?** No. The field comes from `target` of the stored destination, which holds only the host for the kinds `webhook` and `chat`. The URL is a sealed secret, and neither route opens it.
- **Does an address of a person show?** No. An `email` destination and a delivery to a personal contact show no `sinkHost`.
- **What if the URL changes between the read and the send?** The change suspends the subscription, and the redelivery answers 409 until its creator approves the new URL. The answer of the redelivery shows the host at that time.
