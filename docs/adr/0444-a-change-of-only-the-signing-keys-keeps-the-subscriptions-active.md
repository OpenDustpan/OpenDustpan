# 444. A change of only the signing keys keeps the subscriptions of a webhook active

Status: accepted · 2026-12-22. Records a decision of the project owner of 22 December 2026. Accepts option A of RFC 149

Changes:

- Changes ADR 149 decision 12: a change of only the signing keys of a webhook sink suspends and skips nothing.

## Context

ADR 145 decision 22 describes a rotation: "a person adds a second secret, moves
the receiver to it, and then deletes the first. During the change, each delivery
carries both signatures, so the receiver refuses no delivery."

ADR 149 decision 12 says that a change of "the secrets of a sink makes a new
destination that the creators of its subscriptions did not approve". A signing
key is a secret of the sink. So each step of a rotation suspended the
subscriptions and skipped the pending deliveries.
[RFC 149](../rfc/0149-a-rotation-of-signing-keys-and-the-subscriptions.md) gave
the two options.

The reason of ADR 149 decision 12 is the place: "A delivery routed to the old
place is never sent to the new one." A signing key does not name a place. It
proves to the receiver who sent the request.

The lead session put ten questions to the project owner. This one asked if the
subscriptions of a webhook keep running when only the signing key changes, with
a notice to the administrators each time. The owner answered on 22 December
2026, and the lead session passed the answer on:

```text
"Yes to all ten"
```

## Decision

1. **Only the signing keys (owner, 2026-12-22).** A change of only the signing
   keys of a webhook sink keeps each subscription active and each pending
   delivery pending.
2. **A notice each time (owner, 2026-12-22).** Each change of a signing key gives
   the administrators of the scope one notification. It names the key by its ID
   and never holds a value. The audit entry of the change does the same.
3. **Another change suspends, as before (owner, 2026-12-22).** A change of the
   kind, the target or another secret still suspends and skips. The URL of a
   webhook or of a chat sink, and the access token of a chat sink, are such
   secrets. A request that changes a signing key and the URL together suspends.
4. **A new kind of sink suspends (lead, 2026-12-22).** Each change of a secret of
   a sink of another kind suspends, until an ADR says something else for that
   kind.
5. **The last key stays (lead, 2026-12-22).** The server refuses a delete of the
   only signing key of a webhook.
6. **The keys at the send (lead, 2026-12-22).** A pending delivery gets the
   signatures of the keys that are active when the server sends it. A deleted
   key signs nothing more.

## Consequences

- The dispatcher sends a notification only through a subscription, so the notice
  of decision 2 reaches a person only where a subscription selects it. The
  outbox and the audit log always have the record. The guide says so.
- A person rotates a key and loses no notification.
- A person with `namespace:manage-notifications` can add a key without a new
  approval by the creators of the subscriptions. That person knows the new key
  and can sign a request that the receiver accepts, but only after the receiver
  gets the key. The notice and the audit entry show the change.
