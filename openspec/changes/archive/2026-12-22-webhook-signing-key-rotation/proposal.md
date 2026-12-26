---
version: 1
---

Issue: #1296 (first box) and #4152 (rotation).

## Why

**Persona: namespace administrator.** A namespace administrator wants to change the signing key of a webhook, on a schedule or because someone saw the key. Today the only way is to delete the destination and make it again. That deletes the subscriptions first, loses the delivery history, and loses each notification in between.

The user path this change must make work:

1. **Docs page.** The administrator reads "Rotate the signing key" in `docs/guides/notification-destinations.md`.
2. **API.** `POST .../sinks/{sink_id}/signing-keys` makes a second key and answers it once.
3. **Server.** Each request then has one signature of each key.
4. **Receiver.** The administrator gives the receiver the new key and sends a test message.
5. **API.** `DELETE .../sinks/{sink_id}/signing-keys/{key_id}` deletes the old key.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A third key | `409 sink.signing-key-limit`: delete one before you add another | `DELETE .../signing-keys/{key_id}` |
| A delete of the only key | `409 sink.signing-key-last`: add a new one before you delete this one | `POST .../signing-keys` |
| An unknown key ID | `404 sink.signing-key-not-found` | `GET .../sinks/{sink_id}` |
| A destination that is no webhook | `422 sink.no-signing-keys` | `GET .../sinks` |

Evidence for the claims above:

- Main signs and checks with one or two keys. Proof: `pkg/notify/sign.go` (`MaxSigningSecrets`, `Sign`, `Verify`).
- Main has no route that adds or deletes a key. Proof: the paths of `internal/api/apidesc/openapi.json` on main under `/sinks` are the list, one sink and `/test`.
- On main, each change of a secret of a sink suspends its subscriptions and skips their pending deliveries. Proof: `sinkDestinationChanged` in `internal/store/sqlite/notifications.go`.

## What Changes

- Two routes: add a signing key, and delete one by its ID.
- A read of a webhook destination lists the IDs of its keys, the oldest first. It never holds a value.
- A change of the signing keys only is no change of the place that a webhook sends to. The subscriptions stay active and the pending deliveries stay pending. A new URL, and a new access token of a chat destination, suspend as before.
- Each change of a key gives the administrators of the scope one `sink.signing-key-changed`, with the ID of the key.
- A send that reads the sink before a change and its secrets after it tries again later. Before, it abandoned the delivery.

Out of scope:

- A signing key that a person supplies: #1298.
- Other signing schemes: #2452.
- An automatic rotation.

Depends on:

- `events-notifications`, for the e2e receiver that checks each signature.

## Usability

Where the path still costs the person time or surprises them:

- The receiver must split `Dustpan-Signature` at the comma before the rotation starts. It is the first step of the guide.
- A person must read the destination to learn the ID of the old key. The list has the oldest key first.

## ADR check

**ADR 145: One notification model with sinks for email, chat and signed webhooks** (not owner-tagged).

- Changed by: ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315, 334 and 424.
- Current rule: this ADR, with the ADRs above.
- Decision 13: "The server makes the signing key of a webhook and answers it once, at the create. The API never answers a secret again." A second key is also made by the server and answered once, when it is made.
- Decision 21: "`Dustpan-Signature`: one `v1=` value for each active signing secret of the sink, joined with `,`".
- Decision 22: "A webhook sink has one or two active signing secrets. To rotate, a person adds a second secret, moves the receiver to it, and then deletes the first. During the change, each delivery carries both signatures, so the receiver refuses no delivery."
- Effect: this change builds decision 22. The rule that a key is not the place of a sink follows from "the receiver refuses no delivery".
- Conflict: none.

**ADR 149: Hardening of the operations ADRs** (not owner-tagged).

- Decision 12: "a change of the kind, the target or the secrets of a sink makes a new destination that the creators of its subscriptions did not approve", and "A change of only the name of a sink suspends and skips nothing."
- Effect: a signing key is a secret of the sink. With this rule, each step of a rotation suspends the subscriptions and skips the pending deliveries, against ADR 145 decision 22.
- Conflict: none after ADR 444.

**ADR 444: A change of only the signing keys keeps the subscriptions of a webhook active** (owner-tagged).

- Decision 1 (owner, 2026-12-22): "A change of only the signing keys of a webhook sink keeps each subscription active and each pending delivery pending."
- Effect: this change builds ADR 444.
- Conflict: none.

## Open questions

Open questions: none.

Questions considered and answered:

- Can a new key send notifications to a place that nobody approved? No. The URL and the host stay, and a change of either suspends as before.
- Does the old key end on its own? No. ADR 145 decision 22 says that the person deletes it. A key that ends on its own could stop a receiver that did not move.
- What does a replay of the add answer? 409 with the ID of the key, as for the create of a destination.
- What happens when two people add a key at once? The write carries the version that the service read, so one gets `409 sink.conflict`.
