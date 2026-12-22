# A delivery of the Git host starts the operation that acts on it

Issue: #1299.

## Why

A **developer** pushes to a review request, or writes a comment in it, and expects the server to act. The server takes the signed delivery and keeps a receipt, and nothing more happens. The receipt is the only effect:

- `git grep -n 'RecordEventReceipt(' origin/main -- '*.go' ':!*_test.go'` gives the port, the two store adapters and the one call in `pkg/forge/receive.go`. No code reads a receipt.
- `git grep -n 'git_host_event_receipts' origin/main -- 'internal/store/*/queries.sql'` gives the insert and the purge. No query returns a receipt.

A consumer that read the receipts in a second step could lose an event: the server answers 204, stops before the second step, and the redelivery is a `duplicate` for 24 hours. This change closes that gap once, for each consumer that comes later.

The user path after this change has no new step. The operator sets the webhook as the guide says (read only) `docs/guides/connect-github.md`. An event of a kind with a consumer starts one durable operation. When the server cannot start it, the delivery counts as refused with the reason `other`, and the operator finds it and selects "Redeliver", as "Find a lost delivery" in the guide says.

## What Changes

1. A receipt can carry the start of one durable operation. The store writes both in one transaction, or neither.
2. The configuration of the forge service takes one planner for each kind of event. A planner turns a verified event into the operation.
3. The start key of the operation holds the digest of the signed body.

### Not in this change

- A consumer. No kind of event has a planner in the server, so this change starts no operation in a running server. The review request events and the proof comment of an account link are the first consumers. Each comes with its own change.
- A new event kind.
- A poll. See the ADR check.

## What main already does

- The route, the signature check, the two event secrets, the 24-hour receipts, the metric and the installation map: the specification `git-host-webhook-intake`.
- Durable operations with a unique start key: (read only) `pkg/durable/durable.go`.
- The stable host of the webhook address in the guide: (read only) `docs/guides/connect-github.md`, "Webhooks and a federation".

## Usability

Nothing changes for a person until a consumer exists. Each consumer then shows its result in its own API. What still costs the operator time: GitHub shows the answer 204 as a success, also for a refused delivery. The guide says how to find one.

## ADR check

Quotes are from `docs/adr/` on main at 6726d8f. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 271: The Forge port, Git host connections and the installation-level GitHub App.** Status line: "Decisions 1 to 11 and 13 are owner decisions." Changed by: ADR 286, 299, 300, 303, 336, 374. Current rule: "this ADR, with ADR 286, 299, 300, 303, 336, 374".

- Decision 4 (owner): "The intake runs in the `api` component. The effects run as durable operations in the `worker` component (ADR 249 decision 2)." This change starts the operation in the intake. No conflict.
- Decision 4 (owner): "The server reads the object through the API before it changes a record." The input of an operation holds IDs, and the operation reads the object. No conflict.
- Decision 4 also says "Each consumer that must not miss an event keeps a poll." ADR 299 changes this decision. See the next entry.

**ADR 299: Review requests and change orders: one integration with the Git host.** Changed by: ADR 328, 359, 368. None changes decision 29.

- Decision 29: "**No polling (owner).** Webhooks, a "Plan again" button and the command `dustpan plan`, one catch-up read at start, and manual redeliveries". So issue #1299's "poll fallback" no longer applies, and this change adds none. A refused delivery stores no receipt, so a manual redelivery works. A redelivery of an event whose operation ended counts with its own reason, `already-handled`, so it is not a silent loss. No conflict.

**ADR 250: Defense in depth for security code** (owner). The design lists each layer with its hostile test. No conflict.

## Open questions

none

Questions considered:

- Which value names the operation? The delivery ID is in a header that no signature covers. A replay of an old body with a new delivery ID, after the receipt is purged, would start the operation again. The body digest is covered by the signature, so it is the key.
- What happens when the operation cannot start? The delivery is refused and no receipt is stored. A stored receipt would turn the redelivery into a duplicate, and the effect would be lost.
- Can one event start more than one operation? No consumer needs it. An operation can start others.
- Does a duplicate start the operation when the first receipt had none? No. A person who adds a consumer later does not get the old events.

The adversarial second pass by a model of another provider did not run: this session has no access to one.
